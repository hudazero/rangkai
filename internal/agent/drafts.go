package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"

	"rangkai/internal/score"
	"rangkai/internal/store"
	"rangkai/internal/timeline"
)

type draftRange struct {
	Clip  string   `json:"klip"`
	Start float64  `json:"mulai"`
	End   *float64 `json:"selesai"`
}

type draftOverlay struct {
	draftRange
	At       *float64 `json:"tampil"`
	Position string   `json:"posisi"`
	WidthPct int      `json:"lebar_persen"`
}

type draftOverlays []draftOverlay

func (layers *draftOverlays) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '{' {
		raw = append(append([]byte{'['}, raw...), ']')
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode((*[]draftOverlay)(layers))
}

type effectArgs struct {
	Camera *struct {
		Type   string `json:"jenis"`
		Amount *int   `json:"persen"`
		Focus  string `json:"fokus"`
	} `json:"kamera"`
	Transition *struct {
		Type     string   `json:"jenis"`
		Duration *float64 `json:"durasi"`
	} `json:"transisi"`
}

func (a effectArgs) apply(seg *store.DraftSegment, fps float64, detail *strings.Builder) error {
	if c := a.Camera; c != nil {
		if c.Type == "none" {
			seg.Camera = nil
			detail.WriteString("   Kamera tetap\n")
		} else {
			amount := 8
			if c.Amount != nil {
				amount = *c.Amount
			}
			seg.Camera = &timeline.Camera{Type: c.Type, AmountPct: amount, Focus: c.Focus}
			fmt.Fprintf(detail, "   Kamera %s · %d%%", c.Type, amount)
			if c.Focus != "" {
				fmt.Fprintf(detail, " · fokus %s", c.Focus)
			}
			detail.WriteString("\n")
		}
	}
	if t := a.Transition; t != nil {
		if t.Type == "cut" {
			seg.Transition = nil
			detail.WriteString("   Potong langsung\n")
		} else {
			seconds := .3
			if t.Duration != nil {
				seconds = *t.Duration
			}
			if seconds <= 0 || seconds > 1 {
				return argErr("%s", timeline.ErrTransition)
			}
			n := int(math.Round(fps * seconds))
			seg.Transition = &timeline.Transition{Type: t.Type, Frames: n}
			fmt.Fprintf(detail, "   Transisi %s · %.3f dtk\n", t.Type, float64(n)/fps)
		}
	}
	return nil
}

func readDraft(ctx context.Context, tc *toolCtx, raw json.RawMessage) (result, error) {
	var args struct {
		ID int64 `json:"id"`
	}
	if err := decodeArgs(raw, &args, registry["lihat_draf"].fields); err != nil {
		return result{}, err
	}
	var b strings.Builder
	if args.ID == 0 {
		list, err := tc.r.d.Store.ListDrafts(ctx, tc.pid)
		if err != nil {
			return result{}, err
		}
		fmt.Fprintf(&b, "%d draf tersimpan. Maksimal 30 terbaru.\n", len(list))
		for _, d := range list[:min(len(list), 30)] {
			fmt.Fprintf(&b, "#%d revisi %d %s\n", d.ID, d.Revision, wrapData("nama draf", d.Name, 100))
		}
		return result{OK: true, Text: b.String()}, nil
	}
	d, err := tc.r.d.Store.GetDraft(ctx, tc.pid, args.ID)
	if errors.Is(err, store.ErrNotFound) {
		return result{}, argErr("Draf tidak ditemukan.")
	}
	if err != nil {
		return result{}, err
	}
	fps := float64(tc.snap.project.FPS)
	fmt.Fprintf(&b, "Draf #%d revisi %d, %d segmen. Waktu dalam detik.\n", d.ID, d.Revision, len(d.Segments))
	for i, s := range d.Segments {
		fmt.Fprintf(&b, "%d. Klip #%d %.3f–%.3f, volume %.2f", i+1, s.ClipID, float64(s.InFrame)/fps, float64(s.OutFrame)/fps, s.Volume)
		if s.Camera != nil {
			fmt.Fprintf(&b, ", %s %d%% %s", s.Camera.Type, s.Camera.AmountPct, s.Camera.Focus)
		}
		if s.Transition != nil {
			fmt.Fprintf(&b, ", %s %.3f", s.Transition.Type, float64(s.Transition.Frames)/fps)
		}
		for _, l := range s.Layers {
			fmt.Fprintf(&b, ", %s %s +%.3f–%.3f", l.Type, l.Position, float64(l.StartFrame)/fps, float64(l.StartFrame+l.Frames())/fps)
		}
		b.WriteByte('\n')
	}
	return result{OK: true, Text: b.String()}, nil
}

func draftDuration(d store.Draft, snap *snapshot, previous []store.DraftSegment) (float64, error) {
	if err := d.Validate(snap.project.FPS, snap.clips); err != nil {
		return 0, argErr("%s", err)
	}
	fps := float64(snap.project.FPS)
	byID := snap.byID()
	quiet := func(s store.DraftSegment, start, end int) bool {
		c := byID[s.ClipID]
		if s.Volume == 0 || !c.HasAudio {
			return true
		}
		if c.TranscriptStatus != store.TranscriptDone || len(c.TranscriptSegments) == 0 {
			return false
		}
		for _, line := range c.TranscriptSegments {
			if line.Start < float64(end)/fps && line.End > float64(start)/fps {
				return false
			}
		}
		return true
	}
	total := 0
	for i, s := range d.Segments {
		total += s.Advance()
		if n := s.Overlap(); n > 0 && (previous == nil || previous[i].Overlap() != n) {
			next := d.Segments[i+1]
			if !quiet(s, s.OutFrame-n, s.OutFrame) || !quiet(next, next.InFrame, next.InFrame+n) {
				return 0, argErr("Sambungan %d ke %d berisi ucapan atau transkrip belum pasti. Gunakan cut atau fade.", i+1, i+2)
			}
		}
	}
	return float64(total) / fps, nil
}

func prepareEffects(ctx context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var a struct {
		ID       int64  `json:"id"`
		Revision int64  `json:"revisi"`
		Reason   string `json:"alasan"`
		Segments []struct {
			Number int `json:"nomor"`
			effectArgs
		} `json:"segmen"`
	}
	if err := decodeArgs(raw, &a, registry["efek_draf"].fields); err != nil {
		return proposal{}, err
	}
	reason := strings.TrimSpace(sanitize(a.Reason, 500))
	if a.ID < 1 || a.Revision < 1 || reason == "" || len(a.Segments) == 0 || len(a.Segments) > 32 {
		return proposal{}, argErr("Periksa ID, revisi, alasan, dan daftar segmen draf.")
	}
	d, err := tc.r.d.Store.GetDraft(ctx, tc.pid, a.ID)
	if errors.Is(err, store.ErrNotFound) || err == nil && d.Revision != a.Revision {
		return proposal{}, argErr("Draf berubah. Periksa lihat_draf lagi.")
	}
	if err != nil {
		return proposal{}, err
	}
	previous := slices.Clone(d.Segments)
	var detail strings.Builder
	seen := map[int]bool{}
	for _, item := range a.Segments {
		if item.Number < 1 || item.Number > len(d.Segments) || seen[item.Number] || item.Camera == nil && item.Transition == nil {
			return proposal{}, argErr("Periksa nomor dan efek tiap segmen. Gunakan satu entri per segmen.")
		}
		seen[item.Number] = true
		s := &d.Segments[item.Number-1]
		fmt.Fprintf(&detail, "Segmen %d · klip #%d\n", item.Number, s.ClipID)
		if err := item.apply(s, float64(tc.snap.project.FPS), &detail); err != nil {
			return proposal{}, err
		}
	}
	if reflect.DeepEqual(previous, d.Segments) {
		return proposal{NoCard: true, Text: "Efek sudah sama dengan draf asal. Tidak dibuat salinan."}, nil
	}
	duration, err := draftDuration(d, tc.snap, previous)
	if err != nil {
		return proposal{}, err
	}
	d.Name = sanitize(d.Name, 90) + " (efek)"
	fmt.Fprintf(&detail, "\n%s\n\nSimpan salinan tanpa mengubah draf asal atau memulai render.", reason)
	return proposal{Title: fmt.Sprintf("Efek untuk draf #%d revisi %d · %.2f dtk", d.ID, d.Revision, duration), Detail: detail.String(), Args: d}, nil
}

type draftArgs struct {
	Name     string `json:"nama"`
	Reason   string `json:"alasan"`
	Tidy     bool   `json:"rapikan"`
	Segments []struct {
		draftRange
		effectArgs
		Volume   *float64      `json:"volume"`
		Overlays draftOverlays `json:"b_roll"`
		Titles   []struct {
			Text     string   `json:"isi"`
			At       *float64 `json:"tampil"`
			Duration float64  `json:"durasi"`
			Position string   `json:"posisi"`
			Style    string   `json:"gaya"`
		} `json:"teks_layar"`
	} `json:"segmen"`
}

type draftPlan struct {
	draft  store.Draft
	detail string
	reason string
}

func buildDraft(tc *toolCtx, args draftArgs) (draftPlan, error) {
	reason := strings.TrimSpace(sanitize(args.Reason, 500))
	if reason == "" || len(args.Segments) > 32 {
		return draftPlan{}, argErr("Sertakan alasan pemilihan dan paling banyak 32 segmen.")
	}
	d := store.Draft{Name: strings.TrimSpace(sanitize(args.Name, 100))}
	fps := float64(tc.snap.project.FPS)
	frame := func(t float64) int { return int(math.Round(t * fps)) }
	resolve := func(r draftRange, volume float64) (store.DraftCut, string, error) {
		c, err := resolveClip(tc.snap, r.Clip)
		if err != nil {
			return store.DraftCut{}, "", err
		}
		end := c.DurationSec
		if r.End != nil {
			end = *r.End
		}
		if r.Start < 0 || end <= r.Start || r.Start >= c.DurationSec || frame(end) > frame(c.DurationSec) {
			return store.DraftCut{}, "", argErr("Periksa rentang %s. Durasi klip %.3f detik.", c.Label, c.DurationSec)
		}
		cut := store.DraftCut{ClipID: c.ID, MediaRevision: c.MediaRevision, SourceGainDB: c.EditGainDB, InFrame: frame(r.Start), OutFrame: frame(end), Volume: volume}
		return cut, fmt.Sprintf("%s (#%d) %.3f–%.3f dtk", c.Label, c.ID, float64(cut.InFrame)/fps, float64(cut.OutFrame)/fps), nil
	}
	var detail strings.Builder
	for i, s := range args.Segments {
		volume := 1.0
		if s.Volume != nil {
			volume = *s.Volume
		}
		cut, label, err := resolve(s.draftRange, volume)
		if err != nil {
			return draftPlan{}, err
		}
		seg := store.DraftSegment{DraftCut: cut}
		fmt.Fprintf(&detail, "%d. %s · volume %.0f%%\n", i+1, label, cut.Volume*100)
		if err := s.apply(&seg, fps, &detail); err != nil {
			return draftPlan{}, err
		}
		if len(s.Overlays) > 4 || len(s.Titles) > 4 {
			return draftPlan{}, argErr("Segmen %d melebihi batas 4 B-roll atau 4 teks.", i+1)
		}
		for _, b := range s.Overlays {
			if b.At == nil || *b.At < 0 || b.End == nil {
				return draftPlan{}, argErr("Isi waktu tampil dan akhir B-roll.")
			}
			extra, desc, err := resolve(b.draftRange, 0)
			if err != nil {
				return draftPlan{}, err
			}
			start := frame(*b.At)
			placement := "layar penuh"
			if b.Position != "" && b.Position != "full" {
				if b.WidthPct == 0 {
					b.WidthPct = 36
				}
				placement = fmt.Sprintf("%s · %d%%", b.Position, b.WidthPct)
			}
			seg.Layers = append(seg.Layers, store.DraftLayer{
				DraftCut: &extra, Type: "video", StartFrame: start, Position: b.Position, WidthPct: b.WidthPct,
			})
			fmt.Fprintf(&detail, "   B-roll senyap %s pada +%.3f dtk · %s\n", desc, float64(start)/fps, placement)
		}
		for _, title := range s.Titles {
			if title.At == nil || *title.At < 0 || title.Duration <= 0 {
				return draftPlan{}, argErr("Periksa waktu tampil dan durasi teks segmen %d.", i+1)
			}
			if title.Position == "" {
				title.Position = "top"
			}
			if title.Style == "" {
				title.Style = "headline"
			}
			l := store.DraftLayer{
				Type: "text", Text: strings.Join(strings.Fields(sanitize(title.Text, 0)), " "),
				StartFrame: frame(*title.At), DurationFrames: frame(title.Duration),
				Position: title.Position, Style: title.Style,
			}
			seg.Layers = append(seg.Layers, l)
			fmt.Fprintf(&detail, "   Teks “%s” · +%.3f dtk selama %.3f dtk · %s · %s\n",
				l.Text, float64(l.StartFrame)/fps, float64(l.DurationFrames)/fps, l.Position, l.Style)
		}
		d.Segments = append(d.Segments, seg)
	}
	if err := d.Validate(tc.snap.project.FPS, tc.snap.clips); err != nil {
		return draftPlan{}, argErr("%s", err)
	}
	return draftPlan{draft: d, detail: detail.String(), reason: reason}, nil
}

func prepareDraft(ctx context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var args draftArgs
	if err := decodeArgs(raw, &args, registry["susun_draf"].fields); err != nil {
		return proposal{}, err
	}
	return prepareDrafts(ctx, tc, []draftArgs{args})
}

func prepareAlternatives(ctx context.Context, tc *toolCtx, raw json.RawMessage) (proposal, error) {
	var args struct {
		Drafts []draftArgs `json:"draf"`
	}
	if err := decodeArgs(raw, &args, registry["susun_alternatif"].fields); err != nil {
		return proposal{}, err
	}
	if len(args.Drafts) < 2 || len(args.Drafts) > 3 {
		return proposal{}, argErr("%s", store.ErrDraftAlternatives)
	}
	return prepareDrafts(ctx, tc, args.Drafts)
}

func prepareDrafts(ctx context.Context, tc *toolCtx, items []draftArgs) (proposal, error) {
	plans := make([]draftPlan, len(items))
	var tidy []store.Draft
	for i, args := range items {
		plan, err := buildDraft(tc, args)
		if err != nil {
			return proposal{}, err
		}
		plans[i] = plan
		if args.Tidy && len(plan.draft.Segments) > 1 {
			tidy = append(tidy, plan.draft)
		}
	}
	var raw map[int64][]byte
	if len(tidy) > 0 {
		var err error
		raw, err = tc.r.d.Store.DraftFingerprints(ctx, tc.pid, tidy...)
		if err != nil {
			return proposal{}, err
		}
	}
	var detail strings.Builder
	drafts := make([]store.Draft, len(items))
	fps := float64(tc.snap.project.FPS)
	for i, plan := range plans {
		d := plan.draft
		if len(items) > 1 {
			fmt.Fprintf(&detail, "Versi %d · %s\n", i+1, d.Name)
		}
		detail.WriteString(plan.detail)
		if items[i].Tidy && len(d.Segments) > 1 {
			cuts, err := score.SmartCuts(d, tc.snap.project.FPS, tc.snap.clips, raw, tc.r.d.ScoreVersion)
			if err != nil {
				return proposal{}, argErr("%s", err)
			}
			for _, cut := range cuts {
				left, right := &d.Segments[cut.After-1], &d.Segments[cut.After]
				shift := cut.In - right.InFrame
				left.OutFrame, right.InFrame = cut.Out, cut.In
				for j := range right.Layers {
					right.Layers[j].StartFrame -= shift
				}
				fmt.Fprintf(&detail, "\n%s %d → %d. Batas akhir setelah penyesuaian %.3f dtk, masuk berikutnya %.3f dtk. Lapisan mengikuti waktu sumber.\n",
					cut.Reason, cut.After, cut.After+1, float64(cut.Out)/fps, float64(cut.In)/fps)
			}
		}
		duration, err := draftDuration(d, tc.snap, nil)
		if err != nil {
			return proposal{}, err
		}
		if len(items) == 1 {
			fmt.Fprintf(&detail, "\n%s\n\nSimpan untuk pratinjau. Klip asli tetap utuh. Render belum dimulai.", plan.reason)
			return proposal{Title: fmt.Sprintf("Buat draf “%s” · %.2f dtk", d.Name, duration), Detail: detail.String(), Args: d}, nil
		}
		fmt.Fprintf(&detail, "%.2f dtk · %s\n\n", duration, plan.reason)
		drafts[i] = d
	}
	if err := store.CheckAlternatives(drafts); err != nil {
		return proposal{}, argErr("%s", err)
	}
	detail.WriteString("Jalankan untuk menyimpan semua versi sebagai draf terpisah tanpa render.")
	return proposal{Title: fmt.Sprintf("Simpan %d alternatif draf", len(drafts)), Detail: detail.String(), Args: drafts}, nil
}

func executeAlternatives(ctx context.Context, tc *toolCtx, eff store.AgentEffect) (result, error) {
	var drafts []store.Draft
	if err := json.Unmarshal(eff.Args, &drafts); err != nil {
		return result{}, fmt.Errorf("argumen alternatif rusak: %w", err)
	}
	if err := tc.r.d.Store.SaveDraftAlternatives(context.WithoutCancel(ctx), tc.pid, drafts); err != nil {
		if errors.Is(err, store.ErrDraftMedia) || errors.Is(err, store.ErrDraftInvalid) || errors.Is(err, store.ErrDraftAlternatives) {
			return result{Text: "Bahan atau susunan berubah. Tidak ada draf disimpan. Minta alternatif baru."}, nil
		}
		return result{}, err
	}
	return result{OK: true, Refresh: true, Text: fmt.Sprintf("%d draf tersimpan. Buka Ranking draf AI untuk membandingkan hasilnya. Render belum dimulai.", len(drafts))}, nil
}

func executeDraft(ctx context.Context, tc *toolCtx, eff store.AgentEffect) (result, error) {
	var d store.Draft
	if err := json.Unmarshal(eff.Args, &d); err != nil {
		return result{}, fmt.Errorf("argumen usulan draf rusak: %w", err)
	}
	save := tc.r.d.Store.SaveDraft
	if eff.Tool == "efek_draf" {
		save = tc.r.d.Store.SaveDraftVariation
	} else if d.ID != 0 || d.Revision != 0 {
		return result{}, store.ErrDraftInvalid
	}
	d, err := save(context.WithoutCancel(ctx), tc.pid, d)
	if errors.Is(err, store.ErrDraftConflict) {
		return result{Text: "Draf asal berubah. Minta usulan efek baru."}, nil
	}
	if errors.Is(err, store.ErrDraftMedia) || errors.Is(err, store.ErrDraftInvalid) || errors.Is(err, store.ErrDraftLayer) || errors.Is(err, store.ErrDraftOverlap) {
		return result{Text: "Klip atau rentang sudah tidak berlaku. Minta susunan baru."}, nil
	}
	if err != nil {
		return result{}, err
	}
	return result{OK: true, Refresh: true, Text: fmt.Sprintf("Draf “%s” (#%d) tersimpan. Buka di Draf video untuk meninjau. Render belum dimulai.", d.Name, d.ID)}, nil
}
