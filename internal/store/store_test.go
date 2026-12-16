package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	st, err := Open(context.Background(), filepath.Join(t.TempDir(), "data", "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func mustProject(t *testing.T, st *Store) Project {
	t.Helper()
	p, err := st.CreateProject(context.Background(), NewProject{Name: "Tes", Width: 1080, Height: 1920, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mustClip(t *testing.T, st *Store, projectID int64, seg Segment) Clip {
	t.Helper()
	ctx := context.Background()
	c, err := st.CreateClip(ctx, projectID, seg, string(seg)+".mp4")
	if err != nil {
		t.Fatal(err)
	}
	c, err = st.MarkClipUploaded(ctx, c.ID, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// mustReady memproses klip sampai siap (seolah worker sudah menormalkannya).
func mustReady(t *testing.T, st *Store, id int64, m ClipMedia) {
	t.Helper()
	if m.DurationSec == 0 {
		m.DurationSec = 2
	}
	if found, err := st.FinishClip(context.Background(), id, m); err != nil || !found {
		t.Fatalf("FinishClip %d: found=%v err=%v", id, found, err)
	}
}

func ptr(id int64) *int64 { return &id }

func TestClipLabelsAndOrder(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)

	mustClip(t, st, p.ID, SegmentCTA)
	h1 := mustClip(t, st, p.ID, SegmentHook)
	mustClip(t, st, p.ID, SegmentHook)
	mustClip(t, st, p.ID, SegmentBody)

	clips, err := st.ListClips(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, c := range clips {
		labels = append(labels, c.Label)
	}
	if got := labels; len(got) != 4 || got[0] != "H1" || got[1] != "H2" || got[2] != "B1" || got[3] != "C1" {
		t.Fatalf("urutan label = %v, ingin [H1 H2 B1 C1]", got)
	}
	if h1.Status != ClipQueued || h1.SizeBytes != 100 {
		t.Fatalf("klip setelah upload: %+v", h1)
	}
	if _, err := st.GetClip(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetClip id salah: err = %v, ingin ErrNotFound", err)
	}
}

func TestClaimIsExclusive(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	const n = 12
	for range n {
		mustClip(t, st, p.ID, SegmentHook)
	}

	// Beberapa goroutine berebut antrian; setiap klip hanya boleh diambil sekali.
	var mu sync.Mutex
	seen := map[int64]int{}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				c, ok, err := st.ClaimQueuedClip(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				if !ok {
					return
				}
				mu.Lock()
				seen[c.ID]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	if len(seen) != n {
		t.Fatalf("klip yang diambil = %d, ingin %d", len(seen), n)
	}
	for id, count := range seen {
		if count != 1 {
			t.Fatalf("klip %d diambil %d kali", id, count)
		}
	}
}

func TestUpsertOutputRequeuesOnlyFailed(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, h.ID, ClipMedia{})
	mustReady(t, st, b.ID, ClipMedia{})
	n := NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: "k", Label: "H1-B1"}

	if q, err := st.UpsertOutput(ctx, n); err != nil || !q {
		t.Fatalf("upsert baru: queued=%v err=%v", q, err)
	}
	if q, _ := st.UpsertOutput(ctx, n); q {
		t.Fatal("output yang masih antri tidak boleh diantrikan ulang")
	}

	o, ok, err := st.ClaimQueuedOutput(ctx)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if err := st.FailOutput(ctx, o.ID, o.Rev, "rusak"); err != nil {
		t.Fatal(err)
	}
	if q, _ := st.UpsertOutput(ctx, n); !q {
		t.Fatal("output gagal harus bisa diantrikan ulang")
	}
	o, _, _ = st.ClaimQueuedOutput(ctx)
	if o.Error != "" {
		t.Fatalf("error lama harus dibersihkan: %q", o.Error)
	}
	if found, err := st.FinishOutput(ctx, o.ID, o.Rev, 6, 1234); err != nil || !found {
		t.Fatalf("finish: found=%v err=%v", found, err)
	}
	if q, _ := st.UpsertOutput(ctx, n); q {
		t.Fatal("output yang sudah selesai tidak boleh dirender ulang")
	}

	got, err := st.GetOutput(ctx, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != OutputDone || got.DurationSec != 6 || got.SizeBytes != 1234 || len(got.ClipIDs()) != 2 {
		t.Fatalf("output selesai: %+v", got)
	}
}

func TestDeleteClipCascadesOutputs(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b1 := mustClip(t, st, p.ID, SegmentBody)
	b2 := mustClip(t, st, p.ID, SegmentBody)
	for i, b := range []Clip{b1, b2} {
		if _, err := st.UpsertOutput(ctx, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: string(rune('a' + i)), Label: "x"}); err != nil {
			t.Fatal(err)
		}
	}

	using, err := st.OutputsUsingClip(ctx, b1.ID)
	if err != nil || len(using) != 1 {
		t.Fatalf("OutputsUsingClip: %d output, err=%v", len(using), err)
	}
	if err := st.DeleteClip(ctx, b1.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteClip(ctx, b1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hapus dua kali: err = %v, ingin ErrNotFound", err)
	}
	outputs, _ := st.ListOutputs(ctx, p.ID)
	if len(outputs) != 1 || *outputs[0].BodyClipID != b2.ID {
		t.Fatalf("output tersisa: %+v", outputs)
	}

	// Klip yang dihapus saat diproses: FinishClip melapor found=false.
	c, _, _ := st.ClaimQueuedClip(ctx)
	if err := st.DeleteClip(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if found, err := st.FinishClip(ctx, c.ID, ClipMedia{DurationSec: 1}); err != nil || found {
		t.Fatalf("FinishClip klip terhapus: found=%v err=%v", found, err)
	}

	if err := st.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if clips, _ := st.ListClips(ctx, p.ID); len(clips) != 0 {
		t.Fatalf("klip harus ikut terhapus bersama proyek: %+v", clips)
	}
}

func TestRecoverInterrupted(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)

	broken, err := st.CreateClip(ctx, p.ID, SegmentHook, "putus.mp4") // upload tidak pernah selesai
	if err != nil {
		t.Fatal(err)
	}
	h := mustClip(t, st, p.ID, SegmentHook)
	h2 := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	if c, _, err := st.ClaimQueuedClip(ctx); err != nil || c.ID != h.ID { // h jadi "processing"
		t.Fatalf("claim klip: %d, err %v", c.ID, err)
	}
	mustReady(t, st, h2.ID, ClipMedia{})
	mustReady(t, st, b.ID, ClipMedia{})
	if _, err := st.UpsertOutput(ctx, NewOutput{ProjectID: p.ID, HookClipID: ptr(h2.ID), BodyClipID: ptr(b.ID), ComboKey: "k", Label: "H2-B1"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.ClaimQueuedOutput(ctx); err != nil || !ok { // output jadi "rendering"
		t.Fatalf("claim output: ok=%v err=%v", ok, err)
	}

	got, err := st.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != broken.ID {
		t.Fatalf("upload terputus = %+v, ingin klip %d", got, broken.ID)
	}
	if c, _ := st.GetClip(ctx, h.ID); c.Status != ClipQueued {
		t.Fatalf("klip processing harus kembali antri, status %q", c.Status)
	}
	if _, err := st.GetClip(ctx, broken.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("klip uploading harus dihapus, err = %v", err)
	}
	outputs, _ := st.ListOutputs(ctx, p.ID)
	if outputs[0].Status != OutputQueued {
		t.Fatalf("output rendering harus kembali antri, status %q", outputs[0].Status)
	}
}

// Id yang dihapus tidak boleh dipakai lagi, supaya tautan unduhan lama tidak
// diam-diam menunjuk ke klip atau video yang berbeda.
func TestIDsNotReused(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()

	p1 := mustProject(t, st)
	h := mustClip(t, st, p1.ID, SegmentHook)
	b := mustClip(t, st, p1.ID, SegmentBody)
	o1 := mustOutput(t, st, NewOutput{ProjectID: p1.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: "a", Label: "x"})

	// Hapus baris terakhir di tiap tabel: tanpa AUTOINCREMENT SQLite akan
	// memberikan id yang sama ke baris berikutnya.
	if err := st.DeleteOutput(ctx, o1.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteClip(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	b2 := mustClip(t, st, p1.ID, SegmentBody)
	if b2.ID <= b.ID {
		t.Errorf("klip baru mendapat id %d, padahal id %d sudah pernah dipakai", b2.ID, b.ID)
	}
	o2 := mustOutput(t, st, NewOutput{ProjectID: p1.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b2.ID), ComboKey: "b", Label: "x"})
	if o2.ID <= o1.ID {
		t.Errorf("output baru mendapat id %d, padahal id %d sudah pernah dipakai", o2.ID, o1.ID)
	}

	if err := st.DeleteProject(ctx, p1.ID); err != nil {
		t.Fatal(err)
	}
	if p2 := mustProject(t, st); p2.ID <= p1.ID {
		t.Errorf("proyek baru mendapat id %d, padahal id %d sudah pernah dipakai", p2.ID, p1.ID)
	}
}

// mustOutput membuat satu output dan mengembalikannya (UpsertOutput hanya
// melaporkan apakah output masuk antrian).
func mustOutput(t *testing.T, st *Store, n NewOutput) Output {
	t.Helper()
	ctx := context.Background()
	if _, err := st.UpsertOutput(ctx, n); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListOutputs(ctx, n.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range list {
		if o.ComboKey == n.ComboKey {
			return o
		}
	}
	t.Fatalf("output %q tidak ditemukan", n.ComboKey)
	return Output{}
}

func TestDuplicateUploadSameProject(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	other := mustProject(t, st)

	upload := func(projectID int64, seg Segment, name, sha string) (Clip, error) {
		c, err := st.CreateClip(ctx, projectID, seg, name)
		if err != nil {
			t.Fatal(err)
		}
		return st.MarkClipUploaded(ctx, c.ID, 100, sha)
	}

	first, err := upload(p.ID, SegmentHook, "a.mp4", "abc")
	if err != nil {
		t.Fatal(err)
	}
	// File yang sama di segmen lain pada proyek yang sama tetap duplikat.
	_, err = upload(p.ID, SegmentBody, "a-lagi.mp4", "abc")
	var dup *DuplicateError
	if !errors.As(err, &dup) || dup.Existing.ID != first.ID || dup.Existing.Label != "H1" {
		t.Fatalf("upload kedua: err = %v, ingin DuplicateError ke H1", err)
	}
	// Proyek lain boleh memakai file yang sama.
	if _, err := upload(other.ID, SegmentHook, "a.mp4", "abc"); err != nil {
		t.Fatalf("proyek lain: %v", err)
	}
	// Hash kosong (tidak diketahui) tidak pernah dianggap duplikat.
	for range 2 {
		if _, err := upload(p.ID, SegmentCTA, "x.mp4", ""); err != nil {
			t.Fatalf("hash kosong: %v", err)
		}
	}
	// Setelah klip asli dihapus, file yang sama boleh diupload lagi.
	if err := st.DeleteClip(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	pending, _ := st.ListClips(ctx, p.ID)
	for _, c := range pending {
		if c.Status == ClipUploading && c.OriginalName == "a-lagi.mp4" {
			if _, err := st.MarkClipUploaded(ctx, c.ID, 100, "abc"); err != nil {
				t.Fatalf("upload ulang setelah dihapus: %v", err)
			}
		}
	}
}

func TestClaimOutputWaitsForReadyClips(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, h.ID, ClipMedia{NormVersion: 2})
	mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: "k", Label: "H1-B1"})

	if _, ok, err := st.ClaimQueuedOutput(ctx); err != nil || ok {
		t.Fatalf("output dengan klip belum siap tidak boleh diambil: ok=%v err=%v", ok, err)
	}
	mustReady(t, st, b.ID, ClipMedia{NormVersion: 2})
	if _, ok, err := st.ClaimQueuedOutput(ctx); err != nil || !ok {
		t.Fatalf("output dengan semua klip siap harus diambil: ok=%v err=%v", ok, err)
	}
}

func TestFailClipFailsQueuedOutputs(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	o := mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: "k", Label: "H1-B1"})

	if err := st.FailClip(ctx, b.ID, 2, "rusak"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetOutput(ctx, o.ID)
	if got.Status != OutputFailed || got.Error != "Klip B1 gagal diproses." {
		t.Fatalf("output harus ikut gagal: status %q error %q", got.Status, got.Error)
	}
	c, _ := st.GetClip(ctx, b.ID)
	if c.Status != ClipFailed || c.Error != "rusak" || c.NormVersion != 2 {
		t.Fatalf("klip gagal: %+v", c)
	}
}

func TestRecoverInterruptedGivesUp(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h := mustClip(t, st, p.ID, SegmentHook)
	b := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, b.ID, ClipMedia{NormVersion: 2})
	o := mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(h.ID), BodyClipID: ptr(b.ID), ComboKey: "k", Label: "H1-B1"})

	// Klip h membuat server mati berkali-kali saat diproses.
	for i := 1; i <= MaxAttempts; i++ {
		c, ok, err := st.ClaimQueuedClip(ctx)
		if err != nil || !ok || c.ID != h.ID {
			t.Fatalf("percobaan %d: claim ok=%v err=%v klip=%d", i, ok, err, c.ID)
		}
		if _, err := st.RecoverInterrupted(ctx); err != nil {
			t.Fatal(err)
		}
		got, _ := st.GetClip(ctx, h.ID)
		want := ClipQueued
		if i == MaxAttempts {
			want = ClipFailed
		}
		if got.Status != want || got.Attempts != i {
			t.Fatalf("percobaan %d: status %q attempts %d, ingin %q %d", i, got.Status, got.Attempts, want, i)
		}
	}
	got, _ := st.GetClip(ctx, h.ID)
	if got.Error != msgClipCrashed {
		t.Fatalf("pesan error = %q", got.Error)
	}
	if out, _ := st.GetOutput(ctx, o.ID); out.Status != OutputFailed {
		t.Fatalf("output yang memakai klip gagal harus ikut gagal, status %q", out.Status)
	}
	// Selesai dengan sukses mereset hitungan.
	mustReady(t, st, h.ID, ClipMedia{NormVersion: 2})
	if got, _ := st.GetClip(ctx, h.ID); got.Attempts != 0 {
		t.Fatalf("attempts setelah selesai = %d, ingin 0", got.Attempts)
	}
}

func TestRequeueStaleClips(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	old := mustClip(t, st, p.ID, SegmentHook)
	cur := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, old.ID, ClipMedia{NormVersion: 1})
	mustReady(t, st, cur.ID, ClipMedia{NormVersion: 2})
	o := mustOutput(t, st, NewOutput{ProjectID: p.ID, HookClipID: ptr(old.ID), BodyClipID: ptr(cur.ID), ComboKey: "k", Label: "H1-B1"})
	claimed, _, _ := st.ClaimQueuedOutput(ctx)
	if _, err := st.FinishOutput(ctx, claimed.ID, claimed.Rev, 4, 10); err != nil {
		t.Fatal(err)
	}

	clips, outputs, err := st.RequeueStaleClips(ctx, 2)
	if err != nil || clips != 1 || outputs != 1 {
		t.Fatalf("RequeueStaleClips = %d klip, %d output, err %v; ingin 1, 1", clips, outputs, err)
	}
	if c, _ := st.GetClip(ctx, old.ID); c.Status != ClipQueued {
		t.Fatalf("klip versi lama harus antri, status %q", c.Status)
	}
	if c, _ := st.GetClip(ctx, cur.ID); c.Status != ClipReady {
		t.Fatalf("klip versi baru tidak boleh disentuh, status %q", c.Status)
	}
	if got, _ := st.GetOutput(ctx, o.ID); got.Status != OutputQueued {
		t.Fatalf("output harus dirender ulang, status %q", got.Status)
	}
	// Panggilan kedua tidak mengubah apa-apa.
	if clips, outputs, _ := st.RequeueStaleClips(ctx, 2); clips != 0 || outputs != 0 {
		t.Fatalf("panggilan kedua: %d klip, %d output", clips, outputs)
	}
}

func TestSetDuplicatesAndIgnore(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	other := mustProject(t, st)
	h1 := mustClip(t, st, p.ID, SegmentHook)
	h2 := mustClip(t, st, p.ID, SegmentHook)
	h3 := mustClip(t, st, p.ID, SegmentHook)
	foreign := mustClip(t, st, other.ID, SegmentHook)
	for _, c := range []Clip{h1, h2, h3} {
		mustReady(t, st, c.ID, ClipMedia{NormVersion: 2, Fingerprint: []byte("fp")})
	}

	cands, err := st.DedupCandidates(ctx, p.ID)
	if err != nil || len(cands) != 3 || string(cands[0].Fingerprint) != "fp" {
		t.Fatalf("DedupCandidates = %+v, err %v", cands, err)
	}

	// Klip dari proyek lain tidak boleh dijadikan asli.
	if err := st.SetDuplicates(ctx, p.ID, map[int64]int64{h2.ID: h1.ID, h3.ID: foreign.ID}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetClip(ctx, h2.ID)
	if got.DuplicateOf == nil || *got.DuplicateOf != h1.ID {
		t.Fatalf("H2 harus ditandai duplikat H1: %+v", got.DuplicateOf)
	}
	if got, _ := st.GetClip(ctx, h3.ID); got.DuplicateOf != nil {
		t.Fatalf("H3 tidak boleh menunjuk klip proyek lain: %d", *got.DuplicateOf)
	}

	ign, err := st.IgnoreDuplicate(ctx, h2.ID)
	if err != nil || ign.DuplicateOf != nil || !ign.DuplicateIgnored {
		t.Fatalf("IgnoreDuplicate = %+v, err %v", ign, err)
	}
	// Klip yang sudah ditandai "bukan duplikat" tidak ditandai lagi.
	if err := st.SetDuplicates(ctx, p.ID, map[int64]int64{h2.ID: h1.ID}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetClip(ctx, h2.ID); got.DuplicateOf != nil {
		t.Fatal("klip yang diabaikan ditandai duplikat lagi")
	}
	if _, err := st.IgnoreDuplicate(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("IgnoreDuplicate id salah: err = %v", err)
	}

	// Klip asli dihapus: dup_of jadi NULL lewat ON DELETE SET NULL.
	if err := st.SetDuplicates(ctx, p.ID, map[int64]int64{h3.ID: h1.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteClip(ctx, h1.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetClip(ctx, h3.ID); got.DuplicateOf != nil {
		t.Fatal("dup_of harus kosong setelah klip asli dihapus")
	}
}

func TestProjectDeleted(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	check := func(id int64, want bool) {
		t.Helper()
		got, err := st.ProjectDeleted(ctx, id)
		if err != nil || got != want {
			t.Errorf("ProjectDeleted(%d) = %v, %v; ingin %v", id, got, err, want)
		}
	}
	// Database baru: id apa pun belum pernah dipakai, jadi bukan "terhapus".
	check(1, false)
	p1 := mustProject(t, st)
	p2 := mustProject(t, st)
	if err := st.DeleteProject(ctx, p1.ID); err != nil {
		t.Fatal(err)
	}
	check(p1.ID, true)
	check(p2.ID, false)
	check(p2.ID+1, false)
}

func TestDraftAIProjects(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	idle, drafts, arranged := mustProject(t, st), mustProject(t, st), mustProject(t, st)
	if err := st.SetDraftAI(ctx, drafts.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetArranged(ctx, arranged.ID); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListVisionProjects(ctx)
	if err != nil || len(list) != 2 || list[0].ID != arranged.ID || list[1].ID != drafts.ID {
		t.Fatalf("ListVisionProjects = %+v, %v", list, err)
	}
	if err := st.SetDraftAI(ctx, arranged.ID+1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("proyek tidak ada = %v", err)
	}
	for _, value := range []string{"satu", "dua"} {
		if err := st.SaveDraftRank(ctx, idle.ID, "kunci", value); err != nil {
			t.Fatal(err)
		}
	}
	if raw, found, err := st.FindDraftRank(ctx, idle.ID, "kunci"); err != nil || !found || raw != "dua" {
		t.Fatalf("FindDraftRank = %q, %v, %v", raw, found, err)
	}
	if _, found, err := st.FindDraftRank(ctx, drafts.ID, "kunci"); err != nil || found {
		t.Fatalf("penilaian proyek lain terbaca: %v, %v", found, err)
	}
}

func TestScriptBriefsAndProjectLink(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()

	list, err := st.ListScriptBriefs(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("ListScriptBriefs awal = %+v, %v", list, err)
	}

	b, err := st.CreateScriptBrief(ctx, ScriptBriefInput{
		Title:    "DetoGreen Affiliate",
		Product:  "DetoGreen",
		Audience: "Pekerja kantoran",
		Tone:     "Santai persuasif",
		Notes:    "Rekam nyata di dapur atau ruang tamu.",
		Takes: ScriptTakes{
			Hooks:  []ScriptTake{{Script: "Sering begah habis makan siang?", Visual: "Pegang perut sambil tunjuk kaleng teh"}},
			Bodies: []ScriptTake{{Visual: "Tuang seduhan teh hangat ke cangkir kaca", DurationSec: 6}},
			CTAs:   []ScriptTake{{Script: "Coba DetoGreen hari ini lewat keranjang kuning.", Visual: "Angkat kemasan dekat kamera"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if b.ID == 0 || b.Takes.Hooks[0].Label != "H1" || b.Takes.Bodies[0].Label != "B1" || b.Takes.CTAs[0].Label != "C1" {
		t.Fatalf("CreateScriptBrief = %+v", b)
	}
	if b.Takes.Hooks[0].DurationSec < 3 || b.Takes.Bodies[0].DurationSec != 6 {
		t.Fatalf("durasi take = %+v", b.Takes)
	}

	b2, err := st.UpdateScriptBrief(ctx, b.ID, ScriptBriefInput{
		Title:   "DetoGreen Revisi",
		Product: "DetoGreen",
		Takes: ScriptTakes{
			Hooks: []ScriptTake{
				{Script: "Perut terasa penuh?", Visual: "Close-up cangkir teh"},
				{Script: "Ritual sore paling ringan!", Visual: "Aduk teh perlahan"},
			},
			CTAs: []ScriptTake{{Script: "Klik keranjang sekarang.", Visual: "Tunjuk pojok kiri bawah"}},
		},
	})
	if err != nil || b2.Title != "DetoGreen Revisi" || len(b2.Takes.Hooks) != 2 || len(b2.Takes.Bodies) != 0 || b2.Takes.Bodies == nil {
		t.Fatalf("UpdateScriptBrief = %+v, err = %v", b2, err)
	}

	list, err = st.ListScriptBriefs(ctx)
	if err != nil || len(list) != 1 || list[0].Title != "DetoGreen Revisi" {
		t.Fatalf("ListScriptBriefs = %+v, err = %v", list, err)
	}

	p, err := st.CreateProject(ctx, NewProject{Name: "DetoGreen Vid", Width: 1080, Height: 1920, FPS: 30, TrimSilence: true, BriefID: &b.ID})
	if err != nil || p.BriefID == nil || *p.BriefID != b.ID {
		t.Fatalf("CreateProject dengan BriefID = %+v, err = %v", p, err)
	}

	p, err = st.SetProjectBrief(ctx, p.ID, nil)
	if err != nil || p.BriefID != nil {
		t.Fatalf("SetProjectBrief nil = %+v, err = %v", p, err)
	}
	p, err = st.SetProjectBrief(ctx, p.ID, &b.ID)
	if err != nil || p.BriefID == nil || *p.BriefID != b.ID {
		t.Fatalf("SetProjectBrief id = %+v, err = %v", p, err)
	}
	if _, err := st.SetProjectBrief(ctx, 99999, &b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetProjectBrief proyek salah = %v, ingin ErrNotFound", err)
	}

	if err := st.DeleteScriptBrief(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteScriptBrief(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteScriptBrief ulang = %v, ingin ErrNotFound", err)
	}
	if _, err := st.GetScriptBrief(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetScriptBrief terhapus = %v, ingin ErrNotFound", err)
	}
	gotProj, err := st.GetProject(ctx, p.ID)
	if err != nil || gotProj.BriefID != nil {
		t.Fatalf("ON DELETE SET NULL gagal: %+v, err = %v", gotProj, err)
	}
}

func TestReplaceMatrixDraftsEmptyAllowed(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	h1 := mustClip(t, st, p.ID, SegmentHook)
	b1 := mustClip(t, st, p.ID, SegmentBody)
	mustReady(t, st, h1.ID, ClipMedia{DurationSec: 3})
	mustReady(t, st, b1.ID, ClipMedia{DurationSec: 3})
	c1, err := st.GetClip(ctx, h1.ID)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := st.GetClip(ctx, b1.ID)
	if err != nil {
		t.Fatal(err)
	}

	saved, err := st.ReplaceMatrixDrafts(ctx, p.ID, []Draft{{
		Name:        "H1+B1",
		ComboKey:    "1-2",
		Score:       88,
		Recommended: true,
		Reason:      "Nyambung",
		Segments: []DraftSegment{
			{DraftCut: DraftCut{ClipID: h1.ID, MediaRevision: c1.MediaRevision, InFrame: 0, OutFrame: 90, Volume: 1}},
			{DraftCut: DraftCut{ClipID: b1.ID, MediaRevision: c2.MediaRevision, InFrame: 0, OutFrame: 90, Volume: 1}},
		},
	}}, `{"ringkasan":"Awal"}`)
	if err != nil || len(saved) != 1 {
		t.Fatalf("ReplaceMatrixDrafts isi = %+v, err = %v", saved, err)
	}

	empty, err := st.ReplaceMatrixDrafts(ctx, p.ID, nil, `{"ringkasan":"Semua ditolak","ditolak":[{"target":"H1+B1","alasan":"Bentrok"}]}`)
	if err != nil || len(empty) != 0 {
		t.Fatalf("ReplaceMatrixDrafts kosong = %+v, err = %v", empty, err)
	}
	list, err := st.ListDrafts(ctx, p.ID)
	if err != nil || len(list) != 0 {
		t.Fatalf("ListDrafts setelah kosong = %+v, err = %v", list, err)
	}
	gotProj, err := st.GetProject(ctx, p.ID)
	if err != nil || gotProj.MatrixBrief == "" || gotProj.DraftAIAt == nil {
		t.Fatalf("proyek setelah matrix kosong = %+v, err = %v", gotProj, err)
	}
	if _, err := st.ReplaceMatrixDrafts(ctx, 999999, nil, `{}`); !errors.Is(err, ErrNotFound) {
		t.Fatalf("proyek tidak ada err = %v, ingin ErrNotFound", err)
	}
}

func TestProjectBrandingAndWatermarkKey(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p := mustProject(t, st)
	if p.WatermarkKind != "none" || p.WatermarkPos != "top-right" || p.WatermarkOpacity != 75 || p.WatermarkLogoRev != 0 || p.WatermarkKey() != "" {
		t.Fatalf("default branding = %+v, key=%q", p, p.WatermarkKey())
	}

	h1 := mustClip(t, st, p.ID, SegmentHook)
	mustReady(t, st, h1.ID, ClipMedia{DurationSec: 2})
	c1, err := st.GetClip(ctx, h1.ID)
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.SaveDraft(ctx, p.ID, Draft{
		Name: "Draf Uji",
		Segments: []DraftSegment{
			{DraftCut: DraftCut{ClipID: c1.ID, MediaRevision: c1.MediaRevision, InFrame: 0, OutFrame: 60, Volume: 1}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	lblPlain, queued, err := st.QueueDraft(ctx, p.ID, d.ID, d.Revision, false)
	if err != nil || !queued || lblPlain != fmt.Sprintf("D%d-v%d", d.ID, d.Revision) {
		t.Fatalf("QueueDraft polos = %q queued=%v err=%v", lblPlain, queued, err)
	}

	if _, err := st.UpdateProjectBranding(ctx, p.ID, ProjectBranding{WatermarkKind: "logo", WatermarkPos: "top-right", WatermarkOpacity: 75}); !errors.Is(err, ErrNoWatermarkLogo) {
		t.Fatalf("logo tanpa upload err = %v, ingin ErrNoWatermarkLogo", err)
	}

	p, err = st.UpdateProjectBranding(ctx, p.ID, ProjectBranding{
		WatermarkKind:    "text",
		WatermarkText:    "@tokokamu",
		WatermarkPos:     "bottom-left",
		WatermarkOpacity: 60,
		BrandName:        "@brandresmi",
		BrandProduct:     "DetoGreen",
		BrandHashtags:    "#detogreen",
	})
	if err != nil {
		t.Fatal(err)
	}
	wmKey := p.WatermarkKey()
	if len(wmKey) != 8 {
		t.Fatalf("WatermarkKey = %q, ingin 8 hex", wmKey)
	}
	lblWM, queued, err := st.QueueDraft(ctx, p.ID, d.ID, d.Revision, false)
	if err != nil || !queued || lblWM != fmt.Sprintf("D%d-v%d-W%s", d.ID, d.Revision, wmKey) {
		t.Fatalf("QueueDraft watermark = %q queued=%v err=%v", lblWM, queued, err)
	}

	p, err = st.BumpWatermarkLogo(ctx, p.ID)
	if err != nil || p.WatermarkKind != "logo" || p.WatermarkLogoRev != 1 || p.WatermarkKey() == wmKey {
		t.Fatalf("BumpWatermarkLogo = %+v key=%q (lama %q) err=%v", p, p.WatermarkKey(), wmKey, err)
	}
	p, err = st.ClearWatermarkLogo(ctx, p.ID)
	if err != nil || p.WatermarkKind != "none" || p.WatermarkLogoRev != 0 || p.WatermarkKey() != "" {
		t.Fatalf("ClearWatermarkLogo = %+v key=%q err=%v", p, p.WatermarkKey(), err)
	}
}
