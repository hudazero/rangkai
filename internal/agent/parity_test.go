package agent_test

import (
	"context"
	"strings"
	"testing"

	"rangkai/internal/agent"
	"rangkai/internal/storage"
	"rangkai/internal/store"
	"rangkai/internal/subtitle"
)

type idleQueue struct{}

func (idleQueue) Wake()               {}
func (idleQueue) Paused() string      { return "" }
func (idleQueue) ScorePaused() string { return "" }

func TestAgentReadToolsParity(t *testing.T) {
	ctx := context.Background()
	layout := storage.Layout{Root: t.TempDir()}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := st.CreateProject(ctx, store.NewProject{Name: "Paritas", Width: 1080, Height: 1920, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}

	for _, seg := range []store.Segment{store.SegmentHook, store.SegmentBody, store.SegmentCTA} {
		c, err := st.CreateClip(ctx, p.ID, seg, string(seg)+".mp4")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.MarkClipUploaded(ctx, c.ID, 100, ""); err != nil {
			t.Fatal(err)
		}
	}
	for {
		c, ok, err := st.ClaimQueuedClip(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		if _, err := st.FinishClip(ctx, c.ID, store.ClipMedia{DurationSec: 3, SrcDuration: 3, SrcWidth: 1080, SrcHeight: 1920, SrcFPS: 30, HasAudio: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.QueueTranscripts(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		c, ok, err := st.ClaimTranscript(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		if _, err := st.FinishTranscript(ctx, c.ID, "id", []subtitle.Segment{{Start: 0, End: 1, Text: "isi " + c.Label}}); err != nil {
			t.Fatal(err)
		}
	}

	clips, err := st.ListClips(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := st.SaveDraft(ctx, p.ID, store.Draft{
		Name: "Draf Uji",
		Segments: []store.DraftSegment{
			{DraftCut: store.DraftCut{ClipID: clips[0].ID, MediaRevision: clips[0].MediaRevision, InFrame: 0, OutFrame: 60, Volume: 1}},
			{DraftCut: store.DraftCut{ClipID: clips[1].ID, MediaRevision: clips[1].MediaRevision, InFrame: 0, OutFrame: 60, Volume: 1}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.QueueDraft(ctx, p.ID, draft.ID, draft.Revision, false); err != nil {
		t.Fatal(err)
	}

	r := agent.New(agent.Deps{Store: st, Layout: layout, Queue: idleQueue{}, STTEnabled: true})

	clipText, ok, err := agent.RunToolForTest(ctx, r, p.ID, "lihat_klip", `{"klip":["H1"]}`)
	if err != nil || !ok || !strings.Contains(clipText, "Klip H1") {
		t.Fatalf("lihat_klip = %v %v\n%s", ok, err, clipText)
	}
	if strings.Contains(clipText, "potongan manual") || strings.Contains(clipText, "kombinasi") {
		t.Errorf("lihat_klip masih memuat sisa kombinasi klasik:\n%s", clipText)
	}

	draftText, ok, err := agent.RunToolForTest(ctx, r, p.ID, "lihat_draf", `{}`)
	if err != nil || !ok || !strings.Contains(draftText, "Draf Uji") {
		t.Fatalf("lihat_draf = %v %v\n%s", ok, err, draftText)
	}

	outText, ok, err := agent.RunToolForTest(ctx, r, p.ID, "lihat_output", `{}`)
	if err != nil || !ok || !strings.Contains(outText, "D1-v1") {
		t.Fatalf("lihat_output = %v %v\n%s", ok, err, outText)
	}
	if strings.Contains(outText, "pilihan:") || strings.Contains(outText, "usang:") {
		t.Errorf("lihat_output masih memuat kolom pilihan/usang:\n%s", outText)
	}
}
