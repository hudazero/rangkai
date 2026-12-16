package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"rangkai/internal/subtitle"
	"rangkai/internal/timeline"
)

var (
	ErrDraftConflict     = errors.New("Draf sudah berubah atau dihapus. Buka ulang atau simpan sebagai salinan.")
	ErrDraftMedia        = errors.New("Klip belum siap, sudah berubah, atau tidak tersedia di proyek ini.")
	ErrDraftInvalid      = errors.New("Periksa nama draf, jumlah segmen, rentang frame, volume, dan posisi B-roll.")
	ErrDraftLayer        = errors.New("Periksa posisi, durasi, dan isi lapisan. Maksimal 4 B-roll dan 4 teks per segmen, serta 32 B-roll per draf.")
	ErrDraftOverlap      = errors.New("Dua B-roll atau dua teks di segmen yang sama tidak boleh bertumpuk.")
	ErrDraftTranscript   = errors.New("Transkrip belum siap. Tunggu transkrip selesai atau ekspor tanpa subtitle.")
	ErrDraftAlternatives = errors.New("Ajukan dua atau tiga draf baru dengan nama berbeda. Bedakan pilihan klip, urutan, atau rentang potong setiap draf.")
)

const maxDraftRanks = 200

type Draft struct {
	ID          int64          `json:"draft_id"`
	Name        string         `json:"name"`
	Revision    int64          `json:"revision"`
	Segments    []DraftSegment `json:"segments,omitempty"`
	ComboKey    string         `json:"combo_key,omitempty"`
	Score       int            `json:"score,omitempty"`
	Recommended bool           `json:"recommended,omitempty"`
	Reason      string         `json:"reason,omitempty"`
}

const draftCols = `id, name, revision, segments, combo_key, score, recommended, reason`

type DraftCut struct {
	ClipID        int64   `json:"clip_id"`
	MediaRevision int64   `json:"media_revision"`
	SourceGainDB  float64 `json:"source_gain_db,omitempty"`
	InFrame       int     `json:"in_frame"`
	OutFrame      int     `json:"out_frame"`
	Volume        float64 `json:"volume"`
}

type DraftSegment struct {
	DraftCut
	timeline.Effects
	Layers []DraftLayer `json:"layers,omitempty"`
}

func (s DraftSegment) Advance() int {
	return s.Frames() - s.Overlap()
}

type DraftLayer struct {
	*DraftCut
	Type           string `json:"type"`
	StartFrame     int    `json:"start_frame"`
	Position       string `json:"position,omitempty"`
	WidthPct       int    `json:"width_pct,omitempty"`
	Text           string `json:"text,omitempty"`
	Style          string `json:"style,omitempty"`
	DurationFrames int    `json:"duration_frames,omitempty"`
}

func (c DraftCut) Frames() int { return c.OutFrame - c.InFrame }

func (l DraftLayer) Frames() int {
	if l.DraftCut != nil {
		return l.DraftCut.Frames()
	}
	return l.DurationFrames
}

func (l DraftLayer) valid() bool {
	switch l.Type {
	case "video":
		if l.DraftCut == nil || l.Volume != 0 || l.Text != "" || l.Style != "" || l.DurationFrames != 0 {
			return false
		}
		switch l.Position {
		case "", "full":
			return l.WidthPct == 0
		case "top-left", "top-right", "bottom-left", "bottom-right":
			return l.WidthPct >= 20 && l.WidthPct <= 60
		}
	case "text":
		return l.DraftCut == nil && l.WidthPct == 0 && l.DurationFrames > 0 &&
			(l.Position == "top" || l.Position == "center" || l.Position == "bottom") &&
			(l.Style == "headline" || l.Style == "badge" || l.Style == "cta") &&
			strings.TrimSpace(l.Text) != "" && utf8.RuneCountInString(l.Text) <= 60 &&
			!strings.ContainsAny(l.Text, "{}\\") && strings.IndexFunc(l.Text, unicode.IsControl) < 0
	}
	return false
}

func (d Draft) Validate(fps int, clips []Clip) error {
	if fps <= 0 || strings.TrimSpace(d.Name) == "" || utf8.RuneCountInString(d.Name) > 100 || len(d.Segments) == 0 || len(d.Segments) > 32 {
		return ErrDraftInvalid
	}
	ready := make(map[int64]Clip, len(clips))
	for _, c := range clips {
		if c.Status == ClipReady && c.DuplicateOf == nil {
			ready[c.ID] = c
		}
	}
	check := func(cut DraftCut, checkGain bool) error {
		c, ok := ready[cut.ClipID]
		if !ok || cut.MediaRevision != c.MediaRevision || (checkGain && cut.SourceGainDB != c.EditGainDB) {
			return ErrDraftMedia
		}
		if cut.InFrame < 0 || cut.InFrame >= cut.OutFrame || cut.OutFrame > int(math.Round(c.DurationSec*float64(fps))) ||
			math.IsNaN(cut.Volume) || cut.Volume < 0 || cut.Volume > 1 {
			return ErrDraftInvalid
		}
		return nil
	}
	totalVideos := 0
	incoming := 0
	for index, seg := range d.Segments {
		if err := check(seg.DraftCut, true); err != nil {
			return err
		}
		next := 0
		if index+1 < len(d.Segments) {
			next = d.Segments[index+1].Frames()
		}
		if err := seg.Effects.Validate(fps, seg.Frames(), next); err != nil {
			return err
		}
		videos, texts := 0, 0
		for i, l := range seg.Layers {
			if !l.valid() {
				return ErrDraftLayer
			}
			if l.Type == "video" {
				videos++
				totalVideos++
				if err := check(*l.DraftCut, false); err != nil {
					return err
				}
			} else {
				texts++
			}
			if videos > 4 || texts > 4 || totalVideos > 32 || l.StartFrame < 0 || l.StartFrame > seg.Frames()-l.Frames() {
				return ErrDraftLayer
			}
			if l.StartFrame < incoming || l.StartFrame+l.Frames() > seg.Advance() {
				return timeline.ErrLayerBoundary
			}
			for _, prev := range seg.Layers[:i] {
				if prev.Type == l.Type && prev.StartFrame < l.StartFrame+l.Frames() && l.StartFrame < prev.StartFrame+prev.Frames() {
					return ErrDraftOverlap
				}
			}
		}
		incoming = seg.Overlap()
	}
	return nil
}

func (s *Store) ListDrafts(ctx context.Context, projectID int64) ([]Draft, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+draftCols+` FROM drafts WHERE project_id = ? ORDER BY recommended DESC, score DESC, id DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Draft{}
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

func (s *Store) GetDraft(ctx context.Context, projectID, id int64) (Draft, error) {
	return getDraft(ctx, s.db, projectID, id)
}

type DraftRef struct {
	ID       int64 `json:"draft_id"`
	Revision int64 `json:"revision"`
}

func (s *Store) RankingDrafts(ctx context.Context, projectID int64, refs []DraftRef) ([]Draft, error) {
	ids := make([]int64, len(refs))
	indices := make(map[int64]int, len(refs))
	for i, ref := range refs {
		if _, exists := indices[ref.ID]; exists || ref.ID < 1 || ref.Revision < 1 {
			return nil, ErrDraftInvalid
		}
		ids[i], indices[ref.ID] = ref.ID, i
	}
	keys, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+draftCols+` FROM drafts
		WHERE project_id = ? AND id IN (SELECT value FROM json_each(?))`, projectID, string(keys))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]Draft, len(refs))
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			return nil, err
		}
		i := indices[d.ID]
		if d.Revision != refs[i].Revision {
			return nil, ErrDraftConflict
		}
		list[i] = d
		delete(indices, d.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(indices) != 0 {
		return nil, ErrDraftConflict
	}
	return list, nil
}

func (s *Store) DraftFingerprints(ctx context.Context, projectID int64, drafts ...Draft) (map[int64][]byte, error) {
	keys, err := draftSourceIDs(drafts, false)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, fingerprint FROM clips WHERE project_id = ? AND status = 'ready'
		AND fingerprint IS NOT NULL AND id IN (SELECT value FROM json_each(?))`, projectID, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	blobs := make(map[int64][]byte)
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		blobs[id] = raw
	}
	return blobs, rows.Err()
}

func (s *Store) DraftClips(ctx context.Context, projectID int64, drafts []Draft) ([]Clip, error) {
	ids, err := draftSourceIDs(drafts, true)
	if err != nil {
		return nil, err
	}
	return queryClips(ctx, s.db, `WHERE project_id = ? AND id IN (SELECT value FROM json_each(?)) ORDER BY id`, projectID, ids)
}

func getDraft(ctx context.Context, q querier, projectID, id int64) (Draft, error) {
	return scanDraft(q.QueryRowContext(ctx, `SELECT `+draftCols+` FROM drafts WHERE project_id = ? AND id = ?`, projectID, id))
}

func scanDraft(row interface{ Scan(...any) error }) (Draft, error) {
	var d Draft
	var segments string
	var rec int
	err := row.Scan(&d.ID, &d.Name, &d.Revision, &segments, &d.ComboKey, &d.Score, &rec, &d.Reason)
	if err != nil {
		return Draft{}, notFoundIfNoRows(err)
	}
	if err := json.Unmarshal([]byte(segments), &d.Segments); err != nil {
		return Draft{}, err
	}
	d.Recommended = rec != 0
	return d, nil
}

func draftSourceIDs(drafts []Draft, includeLayers bool) (string, error) {
	ids := make([]int64, 0, len(drafts))
	for _, d := range drafts {
		if len(d.Segments) == 0 || len(d.Segments) > 32 {
			return "", ErrDraftInvalid
		}
		for _, seg := range d.Segments {
			ids = append(ids, seg.ClipID)
			if len(seg.Layers) > 8 {
				return "", ErrDraftLayer
			}
			for _, layer := range seg.Layers {
				if includeLayers && layer.Type == "video" && layer.DraftCut != nil {
					ids = append(ids, layer.ClipID)
				}
			}
		}
	}
	keys, err := json.Marshal(ids)
	return string(keys), err
}

func validateDraft(ctx context.Context, q querier, projectID int64, drafts ...Draft) error {
	keys, err := draftSourceIDs(drafts, true)
	if err != nil {
		return err
	}
	var fps int
	if err := q.QueryRowContext(ctx, `SELECT fps FROM projects WHERE id = ?`, projectID).Scan(&fps); err != nil {
		return notFoundIfNoRows(err)
	}
	rows, err := q.QueryContext(ctx, `SELECT id, duration_sec, media_revision, edit_gain_db FROM clips
		WHERE project_id = ? AND status = 'ready' AND dup_of IS NULL
		AND id IN (SELECT value FROM json_each(?))`, projectID, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	var clips []Clip
	for rows.Next() {
		c := Clip{Status: ClipReady}
		if err := rows.Scan(&c.ID, &c.DurationSec, &c.MediaRevision, &c.EditGainDB); err != nil {
			return err
		}
		clips = append(clips, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range drafts {
		if err := d.Validate(fps, clips); err != nil {
			return err
		}
	}
	return nil
}

func CheckAlternatives(drafts []Draft) error {
	if len(drafts) < 2 || len(drafts) > 3 {
		return ErrDraftAlternatives
	}
	for i, d := range drafts {
		if d.ID != 0 || d.Revision != 0 || strings.TrimSpace(d.Name) == "" {
			return ErrDraftAlternatives
		}
		for _, other := range drafts[:i] {
			if strings.EqualFold(strings.TrimSpace(d.Name), strings.TrimSpace(other.Name)) ||
				slices.EqualFunc(d.Segments, other.Segments, func(a, b DraftSegment) bool {
					return a.ClipID == b.ClipID && a.InFrame == b.InFrame && a.OutFrame == b.OutFrame
				}) {
				return ErrDraftAlternatives
			}
		}
	}
	return nil
}

func (s *Store) SaveDraftAlternatives(ctx context.Context, projectID int64, drafts []Draft) error {
	if err := CheckAlternatives(drafts); err != nil {
		return err
	}
	payload, err := json.Marshal(drafts)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := validateDraft(ctx, tx, projectID, drafts...); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO drafts (project_id,name,segments)
		SELECT ?,json_extract(value,'$.name'),json_extract(value,'$.segments')
		FROM json_each(?) ORDER BY key`, projectID, string(payload)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ReplaceMatrixDrafts(ctx context.Context, projectID int64, drafts []Draft, briefJSON string) ([]Draft, error) {
	if len(drafts) > 125 {
		return nil, ErrDraftInvalid
	}
	out := make([]Draft, len(drafts))
	copy(out, drafts)
	for i := range out {
		out[i].Name = strings.TrimSpace(out[i].Name)
		out[i].ID, out[i].Revision = 0, 0
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if len(out) > 0 {
		if err := validateDraft(ctx, tx, projectID, out...); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM drafts WHERE project_id = ?`, projectID); err != nil {
		return nil, err
	}
	for i := range out {
		segs, err := json.Marshal(out[i].Segments)
		if err != nil {
			return nil, err
		}
		rec := 0
		if out[i].Recommended {
			rec = 1
		}
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO drafts (project_id, name, segments, combo_key, score, recommended, reason) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id, revision`,
			projectID, out[i].Name, string(segs), out[i].ComboKey, out[i].Score, rec, out[i].Reason).Scan(&out[i].ID, &out[i].Revision); err != nil {
			return nil, err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE projects SET matrix_brief = ?, draft_ai_at = COALESCE(draft_ai_at, `+nowSQL+`) WHERE id = ?`,
		briefJSON, projectID)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) SaveDraft(ctx context.Context, projectID int64, d Draft) (Draft, error) {
	return s.saveDraft(ctx, projectID, d, false)
}

func (s *Store) SaveDraftVariation(ctx context.Context, projectID int64, d Draft) (Draft, error) {
	return s.saveDraft(ctx, projectID, d, true)
}

func (s *Store) saveDraft(ctx context.Context, projectID int64, d Draft, variation bool) (Draft, error) {
	d.Name = strings.TrimSpace(d.Name)
	if d.ID < 0 || d.Revision < 0 || (d.ID == 0) != (d.Revision == 0) {
		return Draft{}, ErrDraftInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Draft{}, err
	}
	defer tx.Rollback()
	if variation {
		var revision int64
		err := tx.QueryRowContext(ctx, `SELECT revision FROM drafts WHERE id = ? AND project_id = ?`, d.ID, projectID).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) || err == nil && revision != d.Revision {
			return Draft{}, ErrDraftConflict
		}
		if err != nil {
			return Draft{}, err
		}
		d.ID, d.Revision = 0, 0
	}
	if err := validateDraft(ctx, tx, projectID, d); err != nil {
		return Draft{}, err
	}
	segments, err := json.Marshal(d.Segments)
	if err != nil {
		return Draft{}, err
	}
	if d.ID == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO drafts (project_id, name, segments) VALUES (?, ?, ?) RETURNING id, revision`,
			projectID, d.Name, string(segments)).Scan(&d.ID, &d.Revision)
	} else {
		var rec int
		err = tx.QueryRowContext(ctx, `UPDATE drafts SET name = ?, segments = ?, revision = revision + 1
			WHERE id = ? AND project_id = ? AND revision = ? RETURNING revision, combo_key, score, recommended, reason`,
			d.Name, string(segments), d.ID, projectID, d.Revision).Scan(&d.Revision, &d.ComboKey, &d.Score, &rec, &d.Reason)
		if errors.Is(err, sql.ErrNoRows) {
			return Draft{}, ErrDraftConflict
		}
		d.Recommended = rec != 0
	}
	if err != nil {
		return Draft{}, err
	}
	return d, tx.Commit()
}

func (s *Store) UpdateProjectMatrixBrief(ctx context.Context, projectID int64, updateFn func(raw string) (string, bool)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT matrix_brief FROM projects WHERE id = ?`, projectID).Scan(&raw); err != nil {
		return notFoundIfNoRows(err)
	}
	next, changed := updateFn(raw.String)
	if !changed {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE projects SET matrix_brief = ? WHERE id = ?`, next, projectID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CheckDraftMedia(ctx context.Context, projectID, clipID, revision int64, gain float64) error {
	var current int64
	var db float64
	err := s.db.QueryRowContext(ctx, `SELECT media_revision, edit_gain_db FROM clips WHERE project_id = ? AND id = ?
		AND status = 'ready' AND dup_of IS NULL`, projectID, clipID).Scan(&current, &db)
	if err != nil {
		return notFoundIfNoRows(err)
	}
	if current != revision || gain != db {
		return ErrDraftMedia
	}
	return nil
}

func (s *Store) DeleteDraft(ctx context.Context, projectID, id, revision int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM drafts WHERE project_id = ? AND id = ? AND revision = ?`, projectID, id, revision)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrDraftConflict
	}
	return nil
}

type DraftExport struct {
	Draft
	Captions  []subtitle.Segment `json:"captions,omitempty"`
	Watermark *WatermarkExport   `json:"watermark,omitempty"`
}

func (d Draft) captions(ctx context.Context, q querier, projectID int64) ([]subtitle.Segment, error) {
	var fps float64
	if err := q.QueryRowContext(ctx, `SELECT fps FROM projects WHERE id = ?`, projectID).Scan(&fps); err != nil {
		return nil, err
	}
	var activeIDs []int64
	seen := make(map[int64]bool, len(d.Segments))
	for _, seg := range d.Segments {
		if seg.Volume > 0 && !seen[seg.ClipID] {
			seen[seg.ClipID] = true
			activeIDs = append(activeIDs, seg.ClipID)
		}
	}
	if len(activeIDs) == 0 {
		return nil, nil
	}
	keys, err := json.Marshal(activeIDs)
	if err != nil {
		return nil, err
	}
	clips, err := queryClips(ctx, q, `WHERE project_id = ? AND id IN (SELECT value FROM json_each(?))`, projectID, string(keys))
	if err != nil {
		return nil, err
	}
	byID := make(map[int64][]subtitle.Segment)
	for _, c := range clips {
		switch c.TranscriptStatus {
		case TranscriptDone:
			byID[c.ID] = c.Captions()
		case TranscriptSkipped:
		default:
			return nil, ErrDraftTranscript
		}
	}
	var out []subtitle.Segment
	at := 0
	incoming := 0
	for _, seg := range d.Segments {
		if seg.Volume == 0 {
			at += seg.Advance()
			incoming = seg.Overlap()
			continue
		}
		begin := float64(seg.InFrame+(incoming+1)/2) / fps
		end := float64(seg.OutFrame-seg.Overlap()/2) / fps
		offset := float64(at-seg.InFrame) / fps
		for _, line := range byID[seg.ClipID] {
			origDur := line.End - line.Start
			clampedStart := line.Start < begin
			clampedEnd := line.End > end
			line.Start = max(begin, line.Start) + offset
			line.End = min(end, line.End) + offset
			if (clampedStart || clampedEnd) && origDur >= 0.35 && line.End-line.Start < 0.25 {
				continue
			}
			if clampedStart {
				line.Start = math.Floor(line.Start*100+1e-6) / 100
			}
			if clampedEnd {
				line.End = math.Floor(line.End*100+1e-6) / 100
			}
			if line.End > line.Start {
				out = append(out, line)
			}
		}
		at += seg.Advance()
		incoming = seg.Overlap()
	}
	return out, nil
}

func (s *Store) QueueDraft(ctx context.Context, projectID, id, revision int64, subs bool) (string, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	d, err := getDraft(ctx, tx, projectID, id)
	if err != nil {
		return "", false, err
	}
	if d.Revision != revision {
		return "", false, ErrDraftConflict
	}
	if err := validateDraft(ctx, tx, projectID, d); err != nil {
		return "", false, err
	}
	proj, err := getProjectTx(ctx, tx, projectID)
	if err != nil {
		return "", false, err
	}
	job := DraftExport{Draft: d, Watermark: proj.ActiveWatermark()}
	if subs {
		job.Captions, err = d.captions(ctx, tx, projectID)
		if err != nil {
			return "", false, err
		}
	}
	payload, err := json.Marshal(job)
	if err != nil {
		return "", false, err
	}
	label := fmt.Sprintf("D%d-v%d", id, revision)
	if wmKey := proj.WatermarkKey(); wmKey != "" {
		label += "-W" + wmKey
	}
	if subs {
		sum := sha256.Sum256(payload)
		label += fmt.Sprintf("-T%x", sum[:6])
	}
	pos, err := nextQueuePos(ctx, tx)
	if err != nil {
		return "", false, err
	}
	key := "draft:" + label
	queued, err := upsertOutput(ctx, tx, NewOutput{ProjectID: projectID, ComboKey: key, Label: label, Subtitles: subs, QueuePos: pos})
	if err != nil {
		return "", false, err
	}
	if queued {
		if _, err = tx.ExecContext(ctx, `UPDATE outputs SET draft_json = ? WHERE project_id = ? AND combo_key = ?`,
			string(payload), projectID, key); err != nil {
			return "", false, err
		}
	}
	return label, queued, tx.Commit()
}

func (s *Store) DraftExport(ctx context.Context, o Output) (DraftExport, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT draft_json FROM outputs WHERE id = ? AND project_id = ? AND combo_key = ?`,
		o.ID, o.ProjectID, o.ComboKey).Scan(&raw)
	if err != nil {
		return DraftExport{}, notFoundIfNoRows(err)
	}
	var job DraftExport
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return DraftExport{}, err
	}
	return job, validateDraft(ctx, s.db, o.ProjectID, job.Draft)
}

func (s *Store) CheckDraft(ctx context.Context, projectID int64, d Draft) error {
	return validateDraft(ctx, s.db, projectID, d)
}

func (s *Store) FindDraftRank(ctx context.Context, projectID int64, key string) (result string, found bool, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT result FROM draft_ranks WHERE project_id = ? AND input_key = ?`, projectID, key).Scan(&result)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("membaca penilaian draf: %w", err)
	}
	return result, true, nil
}

func (s *Store) SaveDraftRank(ctx context.Context, projectID int64, key, result string) error {
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO draft_ranks (project_id, input_key, result, saved_at)
		SELECT ?, ?, ?, `+nowSQL+`
		WHERE EXISTS (SELECT 1 FROM projects WHERE id = ?)
		ON CONFLICT (project_id, input_key) DO UPDATE SET result = excluded.result, saved_at = excluded.saved_at`,
		projectID, key, result, projectID); err != nil {
		return fmt.Errorf("menyimpan penilaian draf: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM draft_ranks WHERE project_id = ? AND input_key NOT IN (
			SELECT input_key FROM draft_ranks WHERE project_id = ? ORDER BY saved_at DESC LIMIT ?)`,
		projectID, projectID, maxDraftRanks); err != nil {
		return fmt.Errorf("merapikan penilaian draf: %w", err)
	}
	return nil
}

func (s *Store) LastDraftRank(ctx context.Context, projectID int64) (request string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT draft_rank_last FROM projects WHERE id = ?`, projectID).Scan(&request)
	return request, notFoundIfNoRows(err)
}

func (s *Store) SetLastDraftRank(ctx context.Context, projectID int64, request string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET draft_rank_last = ? WHERE id = ?`, request, projectID)
	if err != nil {
		return fmt.Errorf("menyimpan pilihan ranking draf: %w", err)
	}
	return nil
}
