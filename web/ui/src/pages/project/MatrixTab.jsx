import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  Copy,
  Download,
  Maximize2,
  Play,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Square,
  Star,
  Subtitles,
  Upload,
} from 'lucide-react';
import { toast } from 'sonner';
import { api, uploadWatermarkLogo } from '@/lib/api';
import { appendBrandScriptBlock, formatBrandCaption, normalizeHashtags } from '@/lib/branding';
import { fmtClock, fmtDuration, fmtTime, formatDraftComboCode, shortClipName, stripComboPrefix } from '@/lib/format';
import { advance, overlap } from '@/lib/layers';
import { cn } from '@/lib/utils';
import { Stage916 } from '@/components/Stage916';
import { AssessmentStrip, ConfidenceDot } from '@/components/MatrixAssessment';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { Slider } from '@/components/ui/slider';
import { Switch } from '@/components/ui/switch';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { Textarea } from '@/components/ui/textarea';

const SPRITE_QUADRANTS = ['0% 0%', '100% 0%', '0% 100%', '100% 100%'];
const WAVE_BARS = [
  28, 52, 74, 40, 86, 60, 32, 68, 92, 54, 38, 76, 62, 30, 82, 48,
  66, 90, 44, 58, 78, 36, 70, 84, 50, 34, 72, 64, 42, 88, 56, 35,
  68, 80, 46, 60, 74, 38, 64, 50,
];

function cleanLayerText(val) {
  return String(val || '')
    .replace(/\{/g, '(')
    .replace(/\}/g, ')')
    .replace(/\\/g, '/')
    .replace(/[\u0000-\u001F\u007F]/g, ' ')
    .replace(/\s+/g, ' ')
    .trim()
    .slice(0, 60);
}

function comboDurationSec(draft, fps = 30) {
  const frames = (draft?.segments || []).reduce((sum, s) => sum + advance(s), 0);
  return frames / (fps || 30);
}

export function MatrixTab({
  projectId,
  data,
  selectedIds,
  onToggleSelect,
  onSelectRecommended,
  onSelectAll,
  onClearSelection,
  subtitlesOn,
  onToggleSubtitles,
  composing,
  startingAI,
  stoppingAI,
  onStartAI,
  onStopAI,
  onRecompose,
  renderingBatch,
  onRenderBatch,
  onRefresh,
  onNavigate,
}) {
  const stageRef = useRef(null);
  const filmTrackRef = useRef(null);

  const drafts = data?.drafts || [];
  const project = data?.project || null;
  const brief = data?.matrix_brief || null;
  const fps = project?.fps || 30;

  const [activeDraftId, setActiveDraftId] = useState(0);
  const [editSegments, setEditSegments] = useState([]);
  const [editCaption, setEditCaption] = useState('');
  const [editSegIdx, setEditSegIdx] = useState(0);
  const [dirtyDraft, setDirtyDraft] = useState(false);
  const [savingDraft, setSavingDraft] = useState(false);

  const [propTab, setPropTab] = useState('text');
  const [tableMode, setTableMode] = useState('ranking');
  const [safeZoneOn, setSafeZoneOn] = useState(true);
  const [promptOpen, setPromptOpen] = useState(false);
  const [instruction, setInstruction] = useState('');

  const [wmKind, setWmKind] = useState('none');
  const [wmText, setWmText] = useState('');
  const [wmPos, setWmPos] = useState('top-right');
  const [wmOpacity, setWmOpacity] = useState(75);
  const [brandName, setBrandName] = useState('');
  const [brandProduct, setBrandProduct] = useState('');
  const [brandHashtags, setBrandHashtags] = useState('');
  const [uploadingLogo, setUploadingLogo] = useState(false);

  const [playState, setPlayState] = useState({
    playing: false,
    frame: 0,
    totalFrames: 0,
    timeSec: 0,
    totalSec: 0,
    segmentIndex: 0,
  });

  const readyMap = useMemo(() => {
    const m = new Map();
    for (const c of data?.clips || []) {
      if (c.status === 'ready' && c.duration_sec > 0) m.set(c.id, c);
    }
    return m;
  }, [data?.clips]);

  const activeDraft = useMemo(() => {
    if (!drafts.length) return null;
    return drafts.find((d) => d.draft_id === activeDraftId) || drafts[0];
  }, [drafts, activeDraftId]);

  useEffect(() => {
    if (drafts.length > 0 && (!activeDraftId || !drafts.some((d) => d.draft_id === activeDraftId))) {
      setActiveDraftId(drafts[0].draft_id);
    }
  }, [drafts, activeDraftId]);

  useEffect(() => {
    if (brief?.instruksi && !instruction) {
      setInstruction(brief.instruksi);
    }
  }, [brief?.instruksi]);

  useEffect(() => {
    if (!project) return;
    setWmKind(project.watermark_kind || 'none');
    setWmText(project.watermark_text || '');
    setWmPos(project.watermark_pos || 'top-right');
    setWmOpacity(Number(project.watermark_opacity) || 75);
    setBrandName(project.brand_name || '');
    setBrandProduct(project.brand_product || '');
    setBrandHashtags(project.brand_hashtags || '');
  }, [
    project?.id,
    project?.watermark_kind,
    project?.watermark_text,
    project?.watermark_pos,
    project?.watermark_opacity,
    project?.brand_name,
    project?.brand_product,
    project?.brand_hashtags,
  ]);

  const syncedSigRef = useRef('');
  useEffect(() => {
    if (!activeDraft) {
      setEditSegments([]);
      setEditCaption('');
      setDirtyDraft(false);
      syncedSigRef.current = '';
      return;
    }
    const sig = `${activeDraft.draft_id}-v${activeDraft.revision}`;
    if (dirtyDraft && syncedSigRef.current.startsWith(`${activeDraft.draft_id}-`)) {
      return;
    }
    syncedSigRef.current = sig;
    setEditSegments(JSON.parse(JSON.stringify(activeDraft.segments || [])));
    const comboCap = brief?.naskah_kombinasi?.[activeDraft.combo_key]?.caption || brief?.caption_utama || '';
    setEditCaption(comboCap);
    setEditSegIdx(0);
    setDirtyDraft(false);
  }, [activeDraft?.draft_id, activeDraft?.revision, brief]);

  useEffect(() => {
    if (playState.playing && playState.segmentIndex >= 0 && playState.segmentIndex < editSegments.length) {
      setEditSegIdx(playState.segmentIndex);
    }
  }, [playState.playing, playState.segmentIndex, editSegments.length]);

  function outputForDraft(d) {
    if (!d) return null;
    const wmKey = data?.watermark_key || '';
    const prefix = `D${d.draft_id}-v${d.revision}${wmKey ? `-W${wmKey}` : ''}`;
    const outs = data?.outputs || [];
    const matching = outs.filter((o) => (subtitlesOn
      ? (o.subtitles && o.label.startsWith(`${prefix}-T`))
      : (!o.subtitles && o.label === prefix)));
    if (matching.length) return matching[matching.length - 1];
    return outs.find((o) => o.status === 'done' && (o.label === prefix || o.label.startsWith(`${prefix}-T`))) || null;
  }

  function updateSegmentLayer(segIdx, rawText, pos) {
    setEditSegments((prev) => {
      const next = prev.map((s) => ({ ...s, layers: Array.isArray(s.layers) ? [...s.layers] : [] }));
      const seg = next[segIdx];
      if (!seg) return prev;
      const existing = seg.layers.find((l) => l.type === 'text') || null;
      const cleaned = cleanLayerText(rawText);
      const other = seg.layers.filter((l) => l.type !== 'text');
      if (cleaned) {
        const incoming = segIdx > 0 ? overlap(next[segIdx - 1]) : 0;
        const maxEnd = advance(seg);
        const avail = Math.max(1, maxEnd - incoming);
        const pad = Math.min(5, Math.max(0, Math.floor(avail / 6)));
        const startFrame = Math.min(maxEnd - 1, Math.max(incoming, existing ? existing.start_frame : incoming + pad));
        const maxDur = Math.max(1, maxEnd - startFrame);
        const durFrames = existing
          ? Math.min(Math.max(1, existing.duration_frames), maxDur)
          : Math.max(1, Math.min(maxDur, maxEnd - startFrame - pad));
        other.push({
          type: 'text',
          start_frame: startFrame,
          duration_frames: durFrames,
          position: pos || existing?.position || 'bottom',
          style: existing?.style || 'headline',
          text: cleaned,
        });
      }
      seg.layers = other;
      return next;
    });
    setDirtyDraft(true);
  }

  async function handleSaveDraftEdits() {
    if (!activeDraft || savingDraft) return false;
    setSavingDraft(true);
    try {
      await api('PUT', `/api/projects/${projectId}/drafts/${activeDraft.draft_id}`, {
        draft_id: activeDraft.draft_id,
        name: activeDraft.name,
        revision: activeDraft.revision,
        segments: editSegments,
        caption: editCaption.trim(),
      });
      setDirtyDraft(false);
      toast.success('Teks layar & caption disimpan.');
      await onRefresh();
      return true;
    } catch (err) {
      toast.error(err.message);
      return false;
    } finally {
      setSavingDraft(false);
    }
  }

  async function saveBranding(overrides = {}) {
    if (!project) return;
    const rev = Number(project.watermark_logo_rev) || 0;
    const nextKindRaw = overrides.watermark_kind ?? wmKind;
    const nextText = (overrides.watermark_text ?? wmText).trim();
    let sendKind = nextKindRaw;
    if (sendKind === 'text' && !nextText) sendKind = 'none';
    if (sendKind === 'logo' && rev <= 0) sendKind = nextText ? 'text' : 'none';

    try {
      await api('PUT', `/api/projects/${projectId}/branding`, {
        watermark_kind: sendKind,
        watermark_text: nextText,
        watermark_pos: overrides.watermark_pos ?? wmPos,
        watermark_opacity: Number(overrides.watermark_opacity ?? wmOpacity) || 75,
        brand_name: (overrides.brand_name ?? brandName).trim(),
        brand_product: (overrides.brand_product ?? brandProduct).trim(),
        brand_hashtags: (overrides.brand_hashtags ?? brandHashtags).trim(),
      });
      onRefresh();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function handleQuickToggleWatermark(checked) {
    if (!checked) {
      setWmKind('none');
      await saveBranding({ watermark_kind: 'none' });
      return;
    }
    const rev = Number(project?.watermark_logo_rev) || 0;
    if (rev > 0 && !wmText.trim()) {
      setWmKind('logo');
      await saveBranding({ watermark_kind: 'logo' });
      return;
    }
    const fallbackText = wmText.trim() || brandName.trim() || `@${(project?.name || 'rangkai').split(/\s+/)[0].toLowerCase().replace(/[^a-z0-9._]/g, '')}`;
    setWmKind('text');
    setWmText(fallbackText);
    await saveBranding({ watermark_kind: 'text', watermark_text: fallbackText });
  }

  async function handleLogoUpload(file) {
    if (!file || uploadingLogo) return;
    setUploadingLogo(true);
    try {
      await uploadWatermarkLogo(projectId, file);
      setWmKind('logo');
      toast.success('Logo watermark tersimpan.');
      onRefresh();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setUploadingLogo(false);
    }
  }

  async function handleDeleteLogo() {
    try {
      await api('DELETE', `/api/projects/${projectId}/watermark/logo`);
      toast.success('Logo watermark dihapus.');
      onRefresh();
    } catch (err) {
      toast.error(err.message);
    }
  }

  function handleAutofillBrand() {
    const prod = String(brief?.produk_utama || '').trim();
    if (!prod) {
      toast.info('Produk utama belum terdeteksi di Brief AI.');
      return;
    }
    const shortProd = prod.split(/[;,]/)[0].trim();
    const firstWord = shortProd.split(/\s+/)[0].replace(/[^a-zA-Z0-9._]/g, '').toLowerCase();
    const nextName = brandName.trim() || (firstWord.length >= 2 ? `@${firstWord}` : '');
    const nextTags = brandHashtags.trim() || (firstWord.length >= 2 ? normalizeHashtags(`#${firstWord}`) : '');
    setBrandProduct(shortProd);
    setBrandName(nextName);
    setBrandHashtags(nextTags);
    saveBranding({
      brand_product: shortProd,
      brand_name: nextName,
      brand_hashtags: nextTags,
    });
    toast.success('Tag produk & brand diisi dari Brief AI.');
  }

  function handleCopyDraftScript(d) {
    if (!d) return;
    const scriptInfo = brief?.naskah_kombinasi?.[d.combo_key];
    const parts = [d.name];
    if (scriptInfo?.formula) parts.push(`Formula: ${scriptInfo.formula}`);
    if (scriptInfo?.baris?.length) {
      parts.push('', 'TIMELINE & SCRIPT:');
      for (const ln of scriptInfo.baris) {
        const line = [`[${fmtTime(ln.mulai_dtk)}–${fmtTime(ln.selesai_dtk)}] ${ln.segmen}`];
        if (ln.teks_layar) line.push(`Layar: "${ln.teks_layar}"`);
        if (ln.narasi) line.push(`${ln.suara_asli ? 'Ucapan' : 'Narasi'}: "${ln.narasi}"`);
        parts.push(line.join(' · '));
      }
    }
    appendBrandScriptBlock(parts, project);
    const fullCap = formatBrandCaption(
      d.draft_id === activeDraft?.draft_id ? editCaption : (scriptInfo?.caption || brief?.caption_utama || ''),
      project,
    );
    if (fullCap) parts.push('', `CAPTION:\n${fullCap}`);
    navigator.clipboard?.writeText(parts.join('\n')).then(
      () => toast.success('Script & caption disalin.'),
      () => toast.error('Gagal menyalin teks.'),
    );
  }

  const filmSegments = useMemo(() => {
    let atFrames = 0;
    return editSegments.map((seg, idx) => {
      const clip = readyMap.get(seg.clip_id);
      const startSec = atFrames / fps;
      const durFrames = advance(seg);
      const endSec = (atFrames + durFrames) / fps;
      atFrames += durFrames;
      const role = clip?.segment === 'hook' ? 'Hook' : clip?.segment === 'body' ? 'Body' : clip?.segment === 'cta' ? 'CTA' : `Seg ${idx + 1}`;
      return {
        idx,
        seg,
        clip,
        role,
        label: clip?.label || `#${idx + 1}`,
        startSec,
        endSec,
        durSec: Math.max(0.2, endSec - startSec),
      };
    });
  }, [editSegments, readyMap, fps]);

  const totalDraftSec = useMemo(
    () => filmSegments.reduce((s, x) => s + x.durSec, 0),
    [filmSegments],
  );

  const playheadPct = totalDraftSec > 0
    ? Math.min(100, Math.max(0, ((playState.timeSec || 0) / totalDraftSec) * 100))
    : 0;

  const currentSegObj = editSegments[editSegIdx] || editSegments[0] || null;
  const currentTextLayer = (currentSegObj?.layers || []).find((l) => l.type === 'text') || null;
  const liveWatermarkedProject = useMemo(() => {
    if (!project) return null;
    return {
      ...project,
      watermark_kind: wmKind,
      watermark_text: wmText,
      watermark_pos: wmPos,
      watermark_opacity: wmOpacity,
      brand_name: brandName,
      brand_product: brandProduct,
      brand_hashtags: brandHashtags,
    };
  }, [project, wmKind, wmText, wmPos, wmOpacity, brandName, brandProduct, brandHashtags]);

  const matrixGrid = useMemo(() => {
    const ready = [...readyMap.values()];
    const hooks = ready.filter((c) => c.segment === 'hook');
    const bodies = ready.filter((c) => c.segment === 'body');
    const ctas = ready.filter((c) => c.segment === 'cta');
    const byClipIds = new Map();
    const usedIds = new Set();
    for (const d of drafts) {
      const k = (d.segments || []).map((s) => s.clip_id).join('-');
      if (k) byClipIds.set(k, d);
      for (const s of d.segments || []) usedIds.add(s.clip_id);
    }
    const rawRows = hooks.length ? hooks : bodies;
    const rows = rawRows.filter((r) => usedIds.has(r.id));
    let rawCols = [];
    if (hooks.length) {
      const bList = bodies.length ? bodies : [null];
      const cList = ctas.length ? ctas : [null];
      for (const b of bList) {
        for (const c of cList) rawCols.push([b, c].filter(Boolean));
      }
    } else {
      rawCols = ctas.map((c) => [c]);
    }
    const cols = rawCols.filter((colClips) =>
      rows.some((r) => byClipIds.has([r, ...colClips].map((c) => c.id).join('-'))),
    );
    return { hooks, rows, cols, byClipIds };
  }, [readyMap, drafts]);

  const activeIndex = activeDraft ? drafts.findIndex((d) => d.draft_id === activeDraft.draft_id) : -1;
  const formulaCount = brief?.formula?.length || (drafts.length ? 1 : 0);
  const rejections = brief?.ditolak || [];
  const totalPoss = brief?.total_kemungkinan || 0;
  const wmActive = (wmKind === 'text' && Boolean(wmText.trim())) || (wmKind === 'logo' && Number(project?.watermark_logo_rev) > 0);
  const aiPipe = data?.ai_pipeline || {};
  const aiRunning = Boolean(aiPipe.running || composing || data?.matrix_composing);
  const pendingClips = aiPipe.pending_clips || 0;
  const aiStage = aiPipe.stage || (data?.matrix_composing || composing ? 'compose' : '');
  const stageDesc = aiStage === 'norm'
    ? 'Tahap 1/3: Menormalisasi video klip secara paralel…'
    : aiStage === 'media'
      ? 'Tahap 2/3: Menganalisis audio (STT) & visual video secara paralel…'
      : 'Tahap 3/3: AI menyusun formula, brief, dan menilai kombinasi…';

  if (drafts.length === 0) {
    return (
      <div className="flex-1 p-6 flex items-center justify-center">
        <div className="max-w-lg w-full rounded-lg border border-border bg-card p-8 text-center space-y-4">
          <Sparkles className="h-8 w-8 text-amber mx-auto" />
          <div className="space-y-1.5">
            <h2 className="text-base font-semibold text-foreground">
              {aiRunning ? 'Proses AI Sedang Berjalan…' : 'Matrix AI Belum Tersedia'}
            </h2>
            <p className="text-xs text-secondary leading-relaxed">
              {aiRunning
                ? stageDesc
                : aiPipe.error
                  ? aiPipe.error
                  : rejections.length > 0
                    ? 'Semua calon kombinasi disaring oleh AI. Ubah Arahan AI atau periksa Bahan Klip.'
                    : 'Upload diproses lokal terlebih dahulu tanpa menghabiskan token. Klik Mulai Proses AI bila klip Hook, Body, dan CTA sudah siap.'}
            </p>
          </div>

          {!aiRunning && (aiPipe.can_start || (data?.clips?.length || 0) >= 2) && (
            <Textarea
              value={instruction}
              onChange={(e) => setInstruction(e.target.value)}
              rows={2}
              maxLength={1000}
              placeholder="Arahan AI opsional (mis. fokus produk DetoGreen saja, durasi ringkas...)"
              className="text-xs text-left"
            />
          )}

          <div className="flex flex-wrap items-center justify-center gap-2.5 pt-1">
            <Button
              type="button"
              variant="secondary"
              size="sm"
              onClick={() => onNavigate(`#/p/${projectId}?tab=clips`)}
            >
              Buka Bahan Klip ({data?.clips?.length || 0})
            </Button>
            {aiRunning ? (
              <Button
                type="button"
                variant="secondary"
                size="sm"
                disabled={stoppingAI}
                onClick={() => onStopAI?.()}
              >
                <Square className="h-3.5 w-3.5 text-red-400" />
                <span>{stoppingAI ? 'Menghentikan…' : 'Hentikan Proses AI'}</span>
              </Button>
            ) : (aiPipe.can_start || (data?.clips?.length || 0) >= 2) && (
              <Button
                type="button"
                size="sm"
                disabled={startingAI || !aiPipe.can_start}
                onClick={() => onStartAI?.(instruction)}
              >
                <Play className="h-3.5 w-3.5" />
                <span>{startingAI ? 'Memulai…' : 'Mulai Proses AI Sekarang'}</span>
              </Button>
            )}
          </div>
        </div>
      </div>
    );
  }

  return (
    <div className="flex-1 flex flex-col gap-4 p-4 lg:p-5 min-w-0">
      {(aiRunning || pendingClips > 0 || aiPipe.error) && (
        <div className={cn(
          'flex flex-wrap items-center justify-between gap-3 rounded-lg border px-4 py-2.5 text-xs',
          aiPipe.error
            ? 'border-red-500/35 bg-red-500/10 text-red-200'
            : 'border-amber/35 bg-amber/10 text-foreground',
        )}>
          <div className="flex items-center gap-2">
            {aiPipe.error
              ? <AlertTriangle className="h-4 w-4 text-red-400 shrink-0" />
              : <Sparkles className="h-4 w-4 text-amber shrink-0" />}
            <span>
              {aiRunning
                ? stageDesc
                : aiPipe.error
                  ? aiPipe.error
                  : `Ada ${pendingClips} klip baru yang belum dianalisis AI.`}
            </span>
          </div>
          {aiRunning ? (
            <Button
              type="button"
              variant="secondary"
              size="xs"
              disabled={stoppingAI}
              onClick={() => onStopAI?.()}
            >
              <Square className="h-3 w-3 text-red-400" />
              <span>{stoppingAI ? 'Menghentikan…' : 'Hentikan AI'}</span>
            </Button>
          ) : pendingClips > 0 && (
            <Button
              type="button"
              size="xs"
              disabled={startingAI}
              onClick={() => onStartAI?.(instruction)}
            >
              <Play className="h-3 w-3" />
              <span>{startingAI ? 'Memulai…' : 'Proses & Susun Ulang'}</span>
            </Button>
          )}
        </div>
      )}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-stretch">
        <section className="xl:col-span-4 rounded-lg border border-border bg-card flex flex-col overflow-hidden">
          <div className="flex items-center justify-between gap-2 border-b border-border px-4 py-2.5">
            <div className="flex items-center gap-2 min-w-0">
              <h2 className="truncate text-xs font-semibold text-foreground num">
                Pratinjau · Matrix #{activeIndex >= 0 ? activeIndex + 1 : 1}
              </h2>
              <Badge variant="default">
                {project?.height > project?.width ? '9:16' : `${project?.width}×${project?.height}`}
              </Badge>
            </div>

            <button
              type="button"
              onClick={() => setSafeZoneOn((v) => !v)}
              title="Tampilkan batas aman UI TikTok / Reels / Shopee"
              className={cn(
                'inline-flex items-center gap-1 rounded px-2 py-0.5 text-[11px] border transition-colors cursor-pointer',
                safeZoneOn
                  ? 'border-red-400/40 bg-red-500/10 text-red-300'
                  : 'border-border text-muted hover:text-secondary',
              )}
            >
              <ShieldCheck className="h-3 w-3" />
              <span>Safe-Zone</span>
            </button>
          </div>

          <div className="flex-1 p-3.5">
            <Stage916
              ref={stageRef}
              projectId={projectId}
              project={liveWatermarkedProject}
              segments={editSegments}
              draftKey={activeDraft ? `${activeDraft.draft_id}` : ''}
              clipsMap={readyMap}
              captions={data?.stt_enabled ? data?.captions : {}}
              subtitlesOn={subtitlesOn}
              safeZoneOn={safeZoneOn}
              onPlayState={setPlayState}
            />
          </div>
        </section>

        <section className="xl:col-span-8 rounded-lg border border-border bg-card flex flex-col overflow-hidden min-w-0">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border px-4 py-2.5">
            <div className="flex items-center gap-2.5 min-w-0">
              <h2 className="text-xs font-semibold text-foreground">Timeline Filmstrip</h2>
              {activeDraft && (
                <Badge variant="amber">{formatDraftComboCode(activeDraft, readyMap)}</Badge>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-2">
              {data?.stt_enabled && (
                <button
                  type="button"
                  onClick={() => onToggleSubtitles(!subtitlesOn)}
                  title="Subtitle suara otomatis"
                  className={cn(
                    'inline-flex items-center gap-1 rounded-md border px-2 py-1 text-[11px] transition-colors cursor-pointer',
                    subtitlesOn
                      ? 'border-amber/50 bg-amber/10 text-amber font-medium'
                      : 'border-border bg-[#0F131B] text-muted hover:text-foreground',
                  )}
                >
                  <Subtitles className="h-3.5 w-3.5" />
                  <span>SUB</span>
                </button>
              )}

              <button
                type="button"
                onClick={() => handleCopyDraftScript(activeDraft)}
                title="Salin script & caption kombinasi ini"
                className="inline-flex items-center gap-1 rounded-md border border-border bg-[#0F131B] px-2 py-1 text-[11px] text-secondary hover:text-foreground transition-colors cursor-pointer"
              >
                <Copy className="h-3 w-3" />
                <span>Salin</span>
              </button>

              <span className="text-xs text-muted num pl-1 border-l border-border">
                00:00 - {fmtClock(totalDraftSec)}
              </span>
            </div>
          </div>

          <div className="flex-1 grid grid-cols-1 lg:grid-cols-[minmax(0,1fr)_280px] divide-y lg:divide-y-0 lg:divide-x divide-border min-w-0">
            <div className="p-4 flex flex-col justify-center min-w-0 space-y-2">
              {brief?.judul_brief && (
                <div className="flex items-center justify-between gap-2 text-xs pb-1">
                  <span className="truncate text-secondary" title={brief.ringkasan || brief.judul_brief}>
                    <strong className="text-foreground">{brief.judul_brief}</strong>
                    {brief.produk_utama ? ` · ${brief.produk_utama}` : ''}
                  </span>
                </div>
              )}

              <div
                ref={filmTrackRef}
                onClick={(e) => {
                  const rect = filmTrackRef.current?.getBoundingClientRect();
                  if (!rect || rect.width <= 0 || totalDraftSec <= 0) return;
                  const ratio = Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width));
                  stageRef.current?.seekSec(ratio * totalDraftSec);
                }}
                className="relative select-none py-3 cursor-pointer"
              >
                <div
                  className="pointer-events-none absolute top-0 bottom-0 z-20 w-[2px] bg-amber transition-[left] duration-75"
                  style={{ left: `${playheadPct}%` }}
                >
                  <span className="absolute -top-1 -left-[5px] h-3 w-3 rounded-full bg-amber shadow" />
                </div>

                <div className="flex gap-1.5 w-full">
                  {filmSegments.map((fs) => {
                    const widthPct = totalDraftSec > 0 ? (fs.durSec / totalDraftSec) * 100 : 33.33;
                    const activeSeg = editSegIdx === fs.idx;
                    const cardUrl = fs.clip?.has_card
                      ? `/api/clips/${fs.clip.id}/card?v=${fs.clip.media_revision || 0}`
                      : '';

                    return (
                      <div
                        key={`${fs.idx}-${fs.clip?.id}`}
                        style={{ width: `${widthPct}%` }}
                        onClick={(e) => {
                          e.stopPropagation();
                          setEditSegIdx(fs.idx);
                          stageRef.current?.jumpSegment(fs.idx);
                        }}
                        className={cn(
                          'min-w-0 flex flex-col gap-1.5 rounded-md transition-all',
                          activeSeg && 'ring-1 ring-amber/75',
                        )}
                      >
                        <div className="rounded-md border border-border bg-[#191F2C] px-2.5 py-1.5 min-w-0">
                          <div className="truncate text-xs font-semibold text-foreground num">
                            {fs.role} {fs.label}
                          </div>
                          <div className="truncate text-[10.5px] text-muted num">
                            {fmtClock(fs.startSec)} - {fmtClock(fs.endSec)}
                          </div>
                        </div>

                        <div className="grid grid-cols-4 gap-0.5 h-[68px] rounded-md overflow-hidden border border-border bg-[#0C1017]">
                          {SPRITE_QUADRANTS.map((pos, qIdx) => (
                            <div
                              key={qIdx}
                              className="h-full w-full bg-[#0E131B]"
                              style={
                                cardUrl
                                  ? {
                                      backgroundImage: `url("${cardUrl}")`,
                                      backgroundPosition: pos,
                                      backgroundSize: '200% 200%',
                                      backgroundRepeat: 'no-repeat',
                                    }
                                  : undefined
                              }
                            />
                          ))}
                        </div>
                      </div>
                    );
                  })}
                </div>

                <div className="mt-2 flex h-9 items-center gap-[2px] rounded-md border border-border bg-[#111621] px-2 overflow-hidden">
                  {WAVE_BARS.map((hPct, idx) => (
                    <span
                      key={idx}
                      className="flex-1 rounded-full bg-secondary/45"
                      style={{ height: `${Math.max(16, Math.round(hPct * 0.34))}px` }}
                    />
                  ))}
                </div>
              </div>

              {activeDraft?.reason && (
                <p className="text-[11.5px] text-secondary line-clamp-2 pt-1">
                  <span className="text-muted">Catatan AI: </span>
                  {activeDraft.reason}
                </p>
              )}

              <AssessmentStrip assessment={brief?.naskah_kombinasi?.[activeDraft?.combo_key]?.penilaian} />
            </div>

            <div className="p-3.5 flex flex-col gap-3 bg-[#10141D]">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[10.5px] font-semibold uppercase tracking-wider text-muted">
                  Properti Klip
                </span>
                <Tabs value={propTab} onValueChange={setPropTab}>
                  <TabsList className="h-7">
                    <TabsTrigger value="text" className="px-2 py-0.5 text-[11px]">Teks</TabsTrigger>
                    <TabsTrigger value="brand" className="px-2 py-0.5 text-[11px]">Caption</TabsTrigger>
                    <TabsTrigger value="wm" className="px-2 py-0.5 text-[11px]">WM</TabsTrigger>
                  </TabsList>
                </Tabs>
              </div>

              {propTab === 'text' && (
                <div className="space-y-3 flex-1 flex flex-col justify-between">
                  <div className="space-y-2.5">
                    <div className="flex items-center gap-1">
                      {filmSegments.map((fs) => (
                        <button
                          key={fs.idx}
                          type="button"
                          onClick={() => {
                            setEditSegIdx(fs.idx);
                            stageRef.current?.jumpSegment(fs.idx);
                          }}
                          className={cn(
                            'flex-1 rounded border py-1 px-1.5 text-[11px] font-semibold num transition-colors cursor-pointer',
                            editSegIdx === fs.idx
                              ? 'border-amber bg-amber/15 text-amber'
                              : 'border-border bg-card text-secondary hover:text-foreground',
                          )}
                        >
                          {fs.label}
                        </button>
                      ))}
                    </div>

                    <div className="rounded-md border border-border bg-card p-2.5 space-y-2">
                      <div className="flex items-center justify-between">
                        <span className="text-xs font-medium text-foreground">
                          Teks Layar ({filmSegments[editSegIdx]?.label || 'Segmen'})
                        </span>
                        <Select
                          value={currentTextLayer?.position || 'bottom'}
                          onValueChange={(pos) => updateSegmentLayer(editSegIdx, currentTextLayer?.text || '', pos)}
                        >
                          <SelectTrigger aria-label="Posisi Teks Layar" className="h-6 w-[108px] px-2 text-[11px]">
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectItem value="bottom">Bawah (18%)</SelectItem>
                            <SelectItem value="center">Tengah</SelectItem>
                            <SelectItem value="top">Atas</SelectItem>
                          </SelectContent>
                        </Select>
                      </div>

                      <Input
                        value={currentTextLayer?.text || ''}
                        maxLength={60}
                        placeholder="Ketik teks di layar video..."
                        aria-label="Teks Layar"
                        onChange={(e) =>
                          updateSegmentLayer(editSegIdx, e.target.value, currentTextLayer?.position || 'bottom')
                        }
                        className="h-8 text-xs"
                      />
                    </div>

                    <div className="flex items-center justify-between rounded-md border border-border bg-card px-3 py-2.5">
                      <div className="min-w-0 pr-2">
                        <div className="text-xs font-medium text-foreground">Watermark</div>
                        <button
                          type="button"
                          onClick={() => setPropTab('wm')}
                          className="truncate text-[11px] text-muted hover:text-amber transition-colors cursor-pointer block max-w-[165px]"
                        >
                          {wmKind === 'logo'
                            ? 'Logo PNG aktif · Atur'
                            : wmText.trim()
                              ? wmText.trim()
                              : 'Klik untuk atur @akun'}
                        </button>
                      </div>
                      <Switch
                        checked={wmActive}
                        onCheckedChange={handleQuickToggleWatermark}
                        aria-label="Aktifkan Watermark"
                      />
                    </div>
                  </div>

                  {dirtyDraft && (
                    <Button
                      type="button"
                      size="sm"
                      className="w-full"
                      disabled={savingDraft}
                      onClick={handleSaveDraftEdits}
                    >
                      {savingDraft ? 'Menyimpan…' : 'Simpan Teks & Caption'}
                    </Button>
                  )}
                </div>
              )}

              {propTab === 'brand' && (
                <div className="space-y-2.5 overflow-y-auto max-h-[250px] pr-0.5">
                  <label className="block space-y-1">
                    <span className="text-[11px] text-secondary">Caption Kombinasi</span>
                    <Textarea
                      value={editCaption}
                      rows={2}
                      maxLength={500}
                      placeholder="Caption untuk postingan ini..."
                      onChange={(e) => {
                        setEditCaption(e.target.value);
                        setDirtyDraft(true);
                      }}
                      className="min-h-[54px] text-xs"
                    />
                  </label>

                  <div className="flex items-center justify-between pt-1 border-t border-border">
                    <span className="text-[11px] font-semibold text-secondary">Tag Produk &amp; Brand</span>
                    {brief?.produk_utama && (
                      <button
                        type="button"
                        onClick={handleAutofillBrand}
                        className="text-[11px] text-amber hover:underline cursor-pointer"
                      >
                        Isi dari Brief
                      </button>
                    )}
                  </div>

                  <Input
                    value={brandName}
                    maxLength={60}
                    placeholder="Akun Brand (Mis. @detogreen.id)"
                    onChange={(e) => setBrandName(e.target.value)}
                    onBlur={() => saveBranding()}
                    className="h-8 text-xs"
                  />
                  <Input
                    value={brandProduct}
                    maxLength={100}
                    placeholder="Nama Produk / SKU"
                    onChange={(e) => setBrandProduct(e.target.value)}
                    onBlur={() => saveBranding()}
                    className="h-8 text-xs"
                  />
                  <Input
                    value={brandHashtags}
                    maxLength={160}
                    placeholder="#detogreen #tehherbal"
                    onChange={(e) => setBrandHashtags(e.target.value)}
                    onBlur={() => saveBranding()}
                    className="h-8 text-xs"
                  />

                  {dirtyDraft && (
                    <Button
                      type="button"
                      size="xs"
                      className="w-full"
                      disabled={savingDraft}
                      onClick={handleSaveDraftEdits}
                    >
                      {savingDraft ? 'Menyimpan…' : 'Simpan Caption'}
                    </Button>
                  )}
                </div>
              )}

              {propTab === 'wm' && (
                <div className="space-y-2.5">
                  <div className="grid grid-cols-3 gap-1 rounded-md border border-border bg-[#0C0F16] p-0.5">
                    {[
                      ['none', 'Mati'],
                      ['text', 'Teks'],
                      ['logo', 'Logo'],
                    ].map(([k, lbl]) => (
                      <button
                        key={k}
                        type="button"
                        onClick={() => {
                          setWmKind(k);
                          saveBranding({ watermark_kind: k });
                        }}
                        className={cn(
                          'rounded py-1 text-[11px] font-medium transition-colors cursor-pointer',
                          wmKind === k ? 'bg-raised text-foreground' : 'text-muted hover:text-secondary',
                        )}
                      >
                        {lbl}
                      </button>
                    ))}
                  </div>

                  {wmKind === 'text' && (
                    <Input
                      value={wmText}
                      maxLength={48}
                      placeholder="Mis. @detogreen.id"
                      aria-label="Teks watermark"
                      onChange={(e) => setWmText(e.target.value)}
                      onBlur={() => saveBranding()}
                      className="h-8 text-xs"
                    />
                  )}

                  {wmKind === 'logo' && (
                    <div className="space-y-2">
                      <label className="flex w-full cursor-pointer items-center justify-center gap-1.5 rounded-md border border-dashed border-border-strong bg-card py-2 text-xs text-secondary hover:border-amber">
                        <input
                          type="file"
                          accept="image/png,image/jpeg,image/gif"
                          className="sr-only"
                          onChange={(e) => {
                            const f = e.target.files?.[0];
                            e.target.value = '';
                            if (f) handleLogoUpload(f);
                          }}
                        />
                        <Upload className="h-3.5 w-3.5 text-amber" />
                        <span>{uploadingLogo ? 'Mengunggah…' : Number(project?.watermark_logo_rev) > 0 ? 'Ganti Logo' : 'Unggah Logo PNG'}</span>
                      </label>
                      {Number(project?.watermark_logo_rev) > 0 && (
                        <div className="flex items-center justify-between rounded border border-border bg-card px-2.5 py-1.5 text-[11px]">
                          <img
                            src={`/api/projects/${projectId}/watermark/logo?rev=${project.watermark_logo_rev}`}
                            alt=""
                            className="h-6 w-6 object-contain rounded"
                          />
                          <span className="text-secondary">Logo aktif</span>
                          <button
                            type="button"
                            onClick={handleDeleteLogo}
                            className="text-red-300 hover:underline cursor-pointer"
                          >
                            Hapus
                          </button>
                        </div>
                      )}
                    </div>
                  )}

                  {wmKind !== 'none' && (
                    <>
                      <Select
                        value={wmPos}
                        onValueChange={(v) => {
                          setWmPos(v);
                          saveBranding({ watermark_pos: v });
                        }}
                      >
                        <SelectTrigger aria-label="Posisi watermark" className="h-8 text-xs">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="top-right">Kanan Atas</SelectItem>
                          <SelectItem value="top-left">Kiri Atas</SelectItem>
                          <SelectItem value="bottom-right">Kanan Bawah (Safe 12%)</SelectItem>
                          <SelectItem value="bottom-left">Kiri Bawah (Safe 12%)</SelectItem>
                        </SelectContent>
                      </Select>

                      <div className="space-y-1.5 pt-0.5">
                        <div className="flex justify-between text-[11px] text-secondary num">
                          <span>Transparansi</span>
                          <span>{wmOpacity}%</span>
                        </div>
                        <Slider
                          min={15}
                          max={100}
                          step={5}
                          value={[wmOpacity]}
                          onValueChange={([v]) => setWmOpacity(v)}
                          onValueCommit={([v]) => saveBranding({ watermark_opacity: v })}
                        />
                      </div>
                    </>
                  )}
                </div>
              )}
            </div>
          </div>
        </section>
      </div>

      <section className="rounded-lg border border-border bg-card overflow-hidden flex-1 flex flex-col">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border px-4 py-3">
          <div className="flex flex-wrap items-center gap-2.5">
            <h2 className="text-sm font-semibold text-foreground">Ranking Formula AI</h2>
            <Badge variant="default">
              {formulaCount} formula aktif
            </Badge>
            {totalPoss > drafts.length && (
              <span className="text-xs text-muted num">
                {drafts.length} lolos dari {totalPoss}
                {brief?.lolos_formula ? ` · ${brief.lolos_formula} cocok formula` : ''}
                {brief?.dipangkas_kuota ? ` · ${brief.dipangkas_kuota} di luar kuota 125` : ''}
              </span>
            )}

            <Tabs value={tableMode} onValueChange={setTableMode} className="ml-1">
              <TabsList className="h-7">
                <TabsTrigger value="ranking" className="px-2.5 py-0.5 text-[11.5px]">Tabel Ranking</TabsTrigger>
                <TabsTrigger value="grid" className="px-2.5 py-0.5 text-[11.5px]">Grid Matriks</TabsTrigger>
                {rejections.length > 0 && (
                  <TabsTrigger value="rejected" className="px-2.5 py-0.5 text-[11.5px] num">
                    Disaring ({rejections.length})
                  </TabsTrigger>
                )}
              </TabsList>
            </Tabs>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={onSelectRecommended}
              className="text-xs text-secondary hover:text-amber transition-colors px-1.5 cursor-pointer"
            >
              Pilih Rekomendasi
            </button>

            <Popover open={promptOpen} onOpenChange={setPromptOpen}>
              <PopoverTrigger asChild>
                <Button type="button" variant="secondary" size="sm">
                  <SlidersHorizontal className="h-3.5 w-3.5" />
                  <span>Arahan AI</span>
                </Button>
              </PopoverTrigger>
              <PopoverContent className="w-80 space-y-3">
                <div className="space-y-1">
                  <div className="text-xs font-semibold text-foreground">Arahan Penyusunan Formula AI</div>
                  <p className="text-[11px] text-muted">
                    Minta AI mengutamakan produk tertentu, durasi singkat, atau gaya pembuka tertentu.
                  </p>
                </div>
                <Textarea
                  value={instruction}
                  onChange={(e) => setInstruction(e.target.value)}
                  rows={3}
                  maxLength={1000}
                  placeholder="Mis. fokus produk DetoGreen saja, durasi di bawah 18 dtk..."
                  className="text-xs"
                />
                <Button
                  type="button"
                  size="sm"
                  className="w-full"
                  disabled={composing || data?.matrix_composing}
                  onClick={async () => {
                    setPromptOpen(false);
                    await onRecompose(instruction.trim());
                  }}
                >
                  {composing || data?.matrix_composing ? 'Menyusun Formula…' : 'Susun Ulang Formula'}
                </Button>
              </PopoverContent>
            </Popover>

            <Button
              type="button"
              size="sm"
              disabled={selectedIds.size === 0 || renderingBatch || composing}
              onClick={async () => {
                if (dirtyDraft) {
                  const ok = await handleSaveDraftEdits();
                  if (!ok) return;
                }
                onRenderBatch();
              }}
            >
              <Download className="h-3.5 w-3.5" />
              <span className="num">
                {renderingBatch ? 'Mengantrekan…' : `Render Terpilih (${selectedIds.size})`}
              </span>
            </Button>
          </div>
        </div>

        {tableMode === 'ranking' && (
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="w-10">
                  <Checkbox
                    checked={drafts.length > 0 && selectedIds.size === drafts.length}
                    aria-label="Pilih semua kombinasi"
                    onCheckedChange={(checked) => {
                      if (checked) onSelectAll();
                      else onClearSelection();
                    }}
                  />
                </TableHead>
                <TableHead className="w-24">Skor</TableHead>
                <TableHead className="w-36">Kombinasi</TableHead>
                <TableHead>Alur Cerita / Struktur</TableHead>
                <TableHead className="w-28">Durasi</TableHead>
                <TableHead className="w-28 text-right pr-5">Status</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {drafts.map((d) => {
                const isSelected = selectedIds.has(d.draft_id);
                const isCurrent = activeDraft?.draft_id === d.draft_id;
                const out = outputForDraft(d);
                const dur = comboDurationSec(d, fps);
                const code = formatDraftComboCode(d, readyMap);
                const titleClean = stripComboPrefix(d.name);
                const formulaName = brief?.naskah_kombinasi?.[d.combo_key]?.formula || '';
                const assessment = brief?.naskah_kombinasi?.[d.combo_key]?.penilaian;
                const unscored = assessment ? !assessment.dinilai_ai : !d.score;

                return (
                  <TableRow
                    key={d.draft_id}
                    data-state={isCurrent ? 'selected' : undefined}
                    onClick={() => {
                      if (dirtyDraft && activeDraft?.draft_id !== d.draft_id) {
                        if (!window.confirm('Perubahan teks layar belum disimpan. Pindah kombinasi tanpa menyimpan?')) {
                          return;
                        }
                      }
                      setActiveDraftId(d.draft_id);
                    }}
                    className="cursor-pointer"
                  >
                    <TableCell onClick={(e) => e.stopPropagation()}>
                      <Checkbox
                        checked={isSelected}
                        aria-label={`Pilih ${d.name}`}
                        onCheckedChange={(checked) => onToggleSelect(d.draft_id, Boolean(checked))}
                      />
                    </TableCell>
                    <TableCell className="num">
                      <span
                        className={cn(
                          'inline-flex items-center gap-1 font-bold',
                          d.recommended ? 'text-amber' : 'text-secondary',
                        )}
                      >
                        <span>{unscored ? '-' : d.score}</span>
                        {d.recommended && <Star className="h-3.5 w-3.5 fill-amber text-amber" />}
                        <ConfidenceDot assessment={assessment} className="ml-0.5" />
                      </span>
                      {unscored && (
                        <div className="text-[10.5px] font-normal text-muted whitespace-nowrap">Belum dinilai AI</div>
                      )}
                    </TableCell>
                    <TableCell className="font-semibold text-foreground num whitespace-nowrap">
                      {code}
                    </TableCell>
                    <TableCell>
                      <div className="font-medium text-foreground">{titleClean}</div>
                      {(formulaName || d.reason) && (
                        <div className="text-xs text-muted line-clamp-1">
                          {formulaName ? `${formulaName} — ` : ''}{d.reason}
                        </div>
                      )}
                    </TableCell>
                    <TableCell className="text-secondary num whitespace-nowrap">
                      {fmtDuration(dur)}
                    </TableCell>
                    <TableCell className="text-right pr-5">
                      {out?.status === 'done' ? (
                        <button
                          type="button"
                          onClick={(e) => {
                            e.stopPropagation();
                            onNavigate(`#/p/${projectId}?tab=outputs`);
                          }}
                          className="cursor-pointer"
                        >
                          <Badge variant="success">Selesai</Badge>
                        </button>
                      ) : out?.status === 'rendering' || out?.status === 'queued' ? (
                        <Badge variant="warning">
                          {out.status === 'rendering' ? 'Dirender' : 'Antri'}
                        </Badge>
                      ) : d.recommended ? (
                        <Badge variant="success">Siap</Badge>
                      ) : (
                        <Badge variant="default">Draft</Badge>
                      )}
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}

        {tableMode === 'grid' && (
          <div className="p-4 overflow-x-auto">
            {matrixGrid.rows.length === 0 || matrixGrid.cols.length === 0 ? (
              <p className="text-xs text-muted">Gunakan Tabel Ranking untuk kombinasi proyek ini.</p>
            ) : (
              <table className="w-full border-separate border-spacing-2 min-w-[620px]">
                <thead>
                  <tr>
                    <th className="w-36 px-2 py-1.5 text-left text-xs font-medium text-muted">
                      {matrixGrid.hooks.length ? 'Hook \\ Body + CTA' : 'Body \\ CTA'}
                    </th>
                    {matrixGrid.cols.map((col, cIdx) => (
                      <th key={cIdx} className="px-2 py-1.5 text-left text-xs font-semibold text-secondary num">
                        <div>{col.map((c) => c.label).join(' + ')}</div>
                        <div className="text-[11px] font-normal text-muted truncate max-w-[180px]">
                          {col.map((c) => shortClipName(c.original_name)).join(' + ')}
                        </div>
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {matrixGrid.rows.map((rowClip) => (
                    <tr key={rowClip.id}>
                      <td className="align-top px-2 py-2 border-r border-border">
                        <div className="text-xs font-bold text-foreground num">{rowClip.label}</div>
                        <div className="text-[11px] text-muted truncate max-w-[130px]">
                          {shortClipName(rowClip.original_name)}
                        </div>
                      </td>
                      {matrixGrid.cols.map((colClips, cIdx) => {
                        const k = [rowClip, ...colClips].map((c) => c.id).join('-');
                        const d = matrixGrid.byClipIds.get(k);
                        if (!d) {
                          return (
                            <td key={cIdx} className="rounded-md border border-dashed border-border bg-[#0E121A] p-3 text-center text-xs text-muted">
                              Disaring AI
                            </td>
                          );
                        }
                        const isChecked = selectedIds.has(d.draft_id);
                        const isCurrent = activeDraft?.draft_id === d.draft_id;
                        const dur = comboDurationSec(d, fps);
                        return (
                          <td
                            key={cIdx}
                            onClick={() => setActiveDraftId(d.draft_id)}
                            className={cn(
                              'rounded-md border p-3 cursor-pointer transition-colors align-top',
                              isCurrent
                                ? 'border-amber bg-amber/10'
                                : 'border-border bg-[#10151F] hover:border-border-strong',
                            )}
                          >
                            <div className="flex items-center justify-between gap-2 mb-1.5">
                              <div onClick={(e) => e.stopPropagation()}>
                                <Checkbox
                                  checked={isChecked}
                                  onCheckedChange={(ck) => onToggleSelect(d.draft_id, Boolean(ck))}
                                />
                              </div>
                              <span className={cn('inline-flex items-center gap-1 text-xs font-bold num', d.recommended ? 'text-amber' : 'text-secondary')}>
                                {d.score || '-'}
                                {d.recommended && <Star className="h-3 w-3 fill-amber text-amber" />}
                              </span>
                            </div>
                            <div className="text-xs font-medium text-foreground line-clamp-2">
                              {stripComboPrefix(d.name)}
                            </div>
                            <div className="mt-1.5 text-[11px] text-muted num">{fmtDuration(dur)}</div>
                          </td>
                        );
                      })}
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </div>
        )}

        {tableMode === 'rejected' && (
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="w-36">Target</TableHead>
                <TableHead className="w-28">Jenis</TableHead>
                <TableHead>Alasan Penyaringan AI</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rejections.map((r, idx) => (
                <TableRow key={idx}>
                  <TableCell className="font-semibold text-amber num">{r.target || '-'}</TableCell>
                  <TableCell className="text-xs text-muted">{r.jenis || 'kombinasi'}</TableCell>
                  <TableCell className="text-secondary">{r.alasan || '-'}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </section>
    </div>
  );
}
