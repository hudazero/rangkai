import React, { useMemo, useState } from 'react';
import {
  AlertTriangle,
  ArrowRight,
  Check,
  Play,
  Plus,
  RefreshCw,
  Square,
  Trash2,
  Upload,
} from 'lucide-react';
import { toast } from 'sonner';
import { api, checkDisk, uploadClips } from '@/lib/api';
import {
  SEGMENTS,
  TRANSCRIPT_PENDING,
  fmtDuration,
  fmtTime,
  num2,
  shortClipName,
} from '@/lib/format';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Progress } from '@/components/ui/progress';

const CLIP_STATUS = {
  uploading: 'Upload',
  queued: 'Antri',
  processing: 'Proses',
  ready: 'Siap',
  failed: 'Gagal',
};

function ClipThumb916({ clip, className }) {
  const hasCard = Boolean(clip?.has_card);
  const style = hasCard
    ? {
        backgroundImage: `url("/api/clips/${clip.id}/card?v=${clip.media_revision || 0}")`,
        backgroundPosition: '0% 0%',
        backgroundSize: '200% 200%',
        backgroundRepeat: 'no-repeat',
      }
    : undefined;

  return (
    <div
      style={style}
      className={cn(
        'flex shrink-0 items-center justify-center rounded-md border border-border-strong bg-[#0C1017] text-xs font-semibold text-muted overflow-hidden',
        className,
      )}
    >
      {!hasCard && (clip?.label || '?')}
    </div>
  );
}

export function ClipsTab({
  projectId,
  data,
  composing,
  startingAI,
  stoppingAI,
  onStartAI,
  onStopAI,
  uploadingMap,
  setUploadingMap,
  onRefresh,
  onNavigate,
}) {
  const [dragSeg, setDragSeg] = useState('');
  const [inspectClipId, setInspectClipId] = useState(0);
  const [txEdits, setTxEdits] = useState({});
  const [savingTx, setSavingTx] = useState(false);
  const [reanalyzing, setReanalyzing] = useState(false);

  const clips = data?.clips || [];
  const drafts = data?.drafts || [];
  const timelines = data?.clip_timelines || {};
  const reviews = data?.ai_reviews || {};
  const brief = data?.matrix_brief || null;

  const clipRejectionMap = useMemo(() => {
    const map = new Map();
    for (const r of brief?.ditolak || []) {
      const target = String(r.target || '').trim().toUpperCase();
      if (target && r.jenis === 'klip' && !map.has(target)) {
        map.set(target, r.alasan);
      }
    }
    return map;
  }, [brief?.ditolak]);

  const usedClipIds = useMemo(() => {
    const s = new Set();
    for (const d of drafts) {
      for (const seg of d.segments || []) s.add(seg.clip_id);
    }
    return s;
  }, [drafts]);

  const aiPipe = data?.ai_pipeline || {};
  const aiRunning = Boolean(aiPipe.running || composing || data?.matrix_composing);
  const aiStage = aiPipe.stage || (data?.matrix_composing || composing ? 'compose' : '');
  const pendingClips = aiPipe.pending_clips || 0;
  const needsCompose = Boolean(aiPipe.needs_compose);
  const canStartAI = Boolean(aiPipe.can_start);
  const uploadingAny = Object.keys(uploadingMap).length > 0;
  const stageLabel = aiStage === 'norm'
    ? '1/3 Normalisasi…'
    : aiStage === 'media'
      ? '2/3 STT & Vision Paralel…'
      : aiStage === 'compose'
        ? '3/3 Menyusun Matrix AI…'
        : 'Proses AI Berjalan…';

  const pipeline = useMemo(() => {
    const readyAll = clips.filter((c) => c.status === 'ready');
    const failedNorm = clips.filter((c) => c.status === 'failed').length;
    const active = readyAll;
    const spoken = active.filter((c) => c.has_audio);
    const narrated = active.filter((c) => (c.transcript_segments?.length || 0) > 0).length;
    const visualOnly = Math.max(0, active.length - narrated);
    const queuedOrProcStt = spoken.some((c) => ['queued', 'processing'].includes(c.transcript_status));
    const unqueuedStt = spoken.some((c) => c.transcript_status === 'none');
    const pendingStt = data?.stt_enabled && (queuedOrProcStt || (aiRunning && unqueuedStt));
    const doneSpoken = spoken.filter((c) => !['none', ...TRANSCRIPT_PENDING].includes(c.transcript_status)).length;
    const vis = data?.ai_vision;
    const visTotal = vis?.total || active.length;
    const visDoneCount = vis?.done || 0;

    return {
      normText: `Normalisasi ${readyAll.length}/${clips.length}`,
      normDone: clips.length > 0 && readyAll.length === clips.length && failedNorm === 0,
      normError: failedNorm > 0,
      sttText: !data?.stt_enabled
        ? `Visual (${active.length})`
        : pendingStt
          ? `Omni Audio STT ${doneSpoken}/${spoken.length}`
          : unqueuedStt && spoken.length > 0
            ? `STT Menunggu Start (${doneSpoken}/${spoken.length})`
            : `Omni Audio STT ${doneSpoken}/${spoken.length || active.length}`,
      sttSub: `${narrated} narasi · ${visualOnly} visual`,
      sttDone: active.length > 0 && (!data?.stt_enabled || (!queuedOrProcStt && !unqueuedStt)),
      visText: !data?.ai_scoring
        ? 'Vision Nonaktif'
        : vis?.off
          ? 'Tanpa Vision'
          : visDoneCount === 0 && !aiRunning && visTotal > 0
            ? `Vision Menunggu Start (${visTotal})`
            : `Native Video AI ${visDoneCount}/${visTotal}`,
      visDone: Boolean(vis && !vis.off && vis.total > 0 && vis.done >= vis.total && !vis.waiting?.length && vis.failed === 0),
      visFailed: Boolean(vis && vis.failed > 0),
      formulaText: aiRunning
        ? stageLabel
        : drafts.length > 0 && pendingClips > 0
          ? `${pendingClips} Klip Menunggu Start`
          : drafts.length > 0
            ? `${drafts.length} Formula Siap`
            : canStartAI
              ? 'Siap Mulai Proses AI'
              : 'Menunggu Klip (min. 2 segmen)',
      formulaReady: drafts.length > 0 && !aiRunning && pendingClips === 0,
    };
  }, [clips, drafts.length, data?.stt_enabled, data?.ai_scoring, data?.ai_vision, aiRunning, stageLabel, pendingClips, canStartAI]);

  async function handleFiles(segKey, segName, rawFiles) {
    const files = [...rawFiles].filter(
      (f) => f.type.startsWith('video/') || /\.(mp4|mov|m4v|webm|mkv|avi|3gp)$/i.test(f.name),
    );
    if (!files.length) {
      toast.error('Pilih file video yang valid (MP4, MOV, WebM, MKV).');
      return;
    }
    if (uploadingMap[segKey] !== undefined) {
      toast.warning(`Tunggu upload ${segName} sebelumnya selesai.`);
      return;
    }
    setUploadingMap((prev) => ({ ...prev, [segKey]: 1 }));
    try {
      const diskErr = await checkDisk(files);
      if (diskErr) throw new Error(diskErr);
      const res = await uploadClips(projectId, segKey, files, (ratio) => {
        setUploadingMap((prev) => ({ ...prev, [segKey]: Math.round(ratio * 100) }));
      });
      toast.success(`${res.clips.length} klip ${segName} berhasil diunggah.`);
    } catch (err) {
      toast.error(err.message);
    } finally {
      setUploadingMap((prev) => {
        const next = { ...prev };
        delete next[segKey];
        return next;
      });
      onRefresh();
    }
  }

  async function handleDeleteClip(c) {
    if (!window.confirm(`Hapus klip ${c.label} (${c.original_name})?`)) return;
    try {
      await api('DELETE', `/api/clips/${c.id}`);
      if (inspectClipId === c.id) setInspectClipId(0);
      toast.success(`Klip ${c.label} dihapus.`);
      onRefresh();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function handleReanalyze() {
    setReanalyzing(true);
    try {
      await api('POST', `/api/projects/${projectId}/drafts/analyze`);
      toast.success('Analisis visual ulang dimulai.');
      onRefresh();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setReanalyzing(false);
    }
  }

  const inspectedClip = useMemo(
    () => clips.find((c) => c.id === inspectClipId) || null,
    [clips, inspectClipId],
  );

  async function handleSaveTranscript(clip) {
    const edits = txEdits[clip.id];
    if (!edits || savingTx) return;
    setSavingTx(true);
    try {
      await api('PUT', `/api/clips/${clip.id}/transcript`, {
        segments: edits.map((text) => ({ text })),
      });
      setTxEdits((prev) => {
        const next = { ...prev };
        delete next[clip.id];
        return next;
      });
      toast.success(`Transkrip ${clip.label} disimpan.`);
      onRefresh();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setSavingTx(false);
    }
  }

  async function handleRetryTranscript(clip) {
    try {
      await api('POST', `/api/clips/${clip.id}/transcript/retry`);
      toast.success(`Deteksi ulang suara ${clip.label} dimulai.`);
      onRefresh();
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <div className="flex-1 flex flex-col min-w-0">
      <header className="border-b border-border px-6 py-4 bg-card/30 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-4">
          <div className="space-y-2">
            <h1 className="text-lg font-semibold tracking-tight text-foreground">
              Bahan Klip <span className="text-muted font-normal">·</span> {data?.project?.name}
            </h1>

            {clips.length > 0 && (
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant={pipeline.normError ? 'destructive' : pipeline.normDone ? 'success' : 'default'}>
                  <span>{pipeline.normText}</span>
                  {pipeline.normDone && <Check className="h-3 w-3" />}
                </Badge>
                <Badge variant={pipeline.sttDone ? 'success' : 'default'} title={pipeline.sttSub}>
                  <span>{pipeline.sttText}</span>
                  {pipeline.sttDone && <Check className="h-3 w-3" />}
                </Badge>
                <Badge variant={pipeline.visFailed ? 'warning' : pipeline.visDone ? 'success' : 'default'}>
                  <span>{pipeline.visText}</span>
                  {pipeline.visDone && <Check className="h-3 w-3" />}
                </Badge>
                <Badge variant={pipeline.formulaReady ? 'amber' : 'default'}>
                  {pipeline.formulaText}
                </Badge>

                <button
                  type="button"
                  disabled={reanalyzing || aiRunning}
                  onClick={handleReanalyze}
                  className="inline-flex items-center gap-1 text-[11px] text-muted hover:text-foreground transition-colors cursor-pointer ml-1 disabled:opacity-50"
                >
                  <RefreshCw className={cn('h-3 w-3', reanalyzing && 'animate-spin')} />
                  <span>Analisis Ulang</span>
                </button>
              </div>
            )}

            {aiPipe.error && (
              <div className="flex items-center gap-2 rounded-md border border-red-500/35 bg-red-500/10 px-3 py-1.5 text-xs text-red-200">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0 text-red-400" />
                <span>{aiPipe.error}</span>
              </div>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2.5">
            {aiRunning ? (
              <Button
                type="button"
                variant="secondary"
                size="sm"
                disabled={stoppingAI}
                onClick={() => onStopAI?.()}
              >
                <Square className="h-3.5 w-3.5 text-red-400" />
                <span>{stoppingAI ? 'Menghentikan…' : 'Hentikan AI'}</span>
              </Button>
            ) : (
              <Button
                type="button"
                variant={drafts.length > 0 && !needsCompose && pendingClips === 0 ? 'secondary' : 'default'}
                size="sm"
                disabled={!canStartAI || startingAI || uploadingAny}
                onClick={() => onStartAI?.('')}
              >
                <Play className="h-3.5 w-3.5" />
                <span>
                  {startingAI
                    ? 'Memulai AI…'
                    : pendingClips > 0 && drafts.length > 0
                      ? 'Proses Klip Baru & Susun AI'
                      : drafts.length > 0 && !needsCompose
                        ? 'Jalankan Ulang AI'
                        : 'Mulai Proses AI'}
                </span>
              </Button>
            )}

            <Button
              type="button"
              variant={drafts.length > 0 && pendingClips === 0 ? 'default' : 'secondary'}
              size="sm"
              onClick={() => onNavigate(`#/p/${projectId}?tab=matrix`)}
            >
              <span>Buka Matrix AI ({drafts.length})</span>
              <ArrowRight className="h-3.5 w-3.5" />
            </Button>
          </div>
        </div>
      </header>

      <div className="flex-1 grid grid-cols-1 lg:grid-cols-3 divide-y lg:divide-y-0 lg:divide-x divide-border">
        {SEGMENTS.map((seg) => {
          const segClips = clips.filter((c) => c.segment === seg.key);
          const totalSec = segClips.reduce(
            (sum, c) => sum + (c.status === 'ready' ? (c.duration_sec || 0) : 0),
            0,
          );
          const upPct = uploadingMap[seg.key];
          const isOver = dragSeg === seg.key;

          return (
            <section
              key={seg.key}
              onDragOver={(e) => {
                e.preventDefault();
                if (dragSeg !== seg.key) setDragSeg(seg.key);
              }}
              onDragLeave={() => {
                if (dragSeg === seg.key) setDragSeg('');
              }}
              onDrop={(e) => {
                e.preventDefault();
                setDragSeg('');
                if (e.dataTransfer?.files?.length) {
                  handleFiles(seg.key, seg.name, e.dataTransfer.files);
                }
              }}
              className={cn(
                'p-5 space-y-3.5 min-w-0 transition-colors',
                isOver && 'bg-amber/5',
              )}
            >
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <h2 className="text-sm font-semibold text-foreground">
                    {seg.name} <span className="text-muted font-normal">·</span>{' '}
                    <span className="num">{segClips.length} klip</span>
                  </h2>
                </div>
                <Badge variant="default">{Math.round(totalSec)} dtk</Badge>
              </div>

              <label className="flex w-full cursor-pointer items-center justify-center gap-2 rounded-lg border border-dashed border-border-strong bg-card/50 py-2.5 px-3 text-xs font-medium text-secondary hover:border-amber hover:text-foreground transition-colors">
                <input
                  type="file"
                  multiple
                  accept="video/*"
                  className="sr-only"
                  aria-label={`Unggah Klip ${seg.name}`}
                  onChange={(e) => {
                    if (e.target.files?.length) handleFiles(seg.key, seg.name, e.target.files);
                    e.target.value = '';
                  }}
                />
                <Plus className="h-3.5 w-3.5 text-amber" />
                <span>Unggah Klip {seg.name}</span>
              </label>

              {upPct !== undefined && (
                <div className="space-y-1">
                  <div className="flex justify-between text-[11px] text-amber num">
                    <span>Mengunggah video {seg.name}…</span>
                    <span>{upPct}%</span>
                  </div>
                  <Progress value={upPct} />
                </div>
              )}

              {segClips.length === 0 ? (
                <div className="rounded-lg border border-border/60 bg-card/30 p-6 text-center space-y-1">
                  <Upload className="h-4 w-4 text-muted mx-auto" />
                  <p className="text-xs text-muted">{seg.hint}</p>
                  <p className="text-[11px] text-muted/80">Tarik & lepas file MP4/MOV ke kolom ini.</p>
                </div>
              ) : (
                <div className="space-y-3">
                  {segClips.map((c) => {
                    const tl = timelines[c.id] || null;
                    const rev = reviews[c.id] || null;
                    const hasAI = c.status === 'ready' && Boolean(rev || tl);
                    const hasSpeech = (c.transcript_segments?.length || 0) > 0;
                    const pendingTx = c.has_audio && TRANSCRIPT_PENDING.includes(c.transcript_status);
                    const modeLabel = c.status !== 'ready'
                      ? (CLIP_STATUS[c.status] || c.status)
                      : pendingTx
                        ? 'Cek suara…'
                        : hasSpeech
                          ? 'Narasi'
                          : 'Visual';

                    const rejReason = clipRejectionMap.get(String(c.label || '').toUpperCase())
                      || (drafts.length > 0 && c.status === 'ready' && !usedClipIds.has(c.id)
                        ? 'Disaring oleh formula AI'
                        : '');

                    const visSummary = tl?.timeline_visual?.[0]?.ringkasan
                      || tl?.produk
                      || rev?.produk
                      || shortClipName(c.original_name);
                    const camNote = tl?.gerakan_kamera ? `Kamera: ${tl.gerakan_kamera}` : '';

                    return (
                      <div
                        key={c.id}
                        onClick={() => {
                          if (c.status === 'ready') setInspectClipId(c.id);
                        }}
                        className={cn(
                          'group relative flex gap-3.5 rounded-lg border border-border bg-card p-3 transition-colors',
                          c.status === 'ready' && 'cursor-pointer hover:border-border-strong hover:bg-raised/40',
                          c.status === 'failed' && 'border-red-500/40',
                        )}
                      >
                        <ClipThumb916 clip={c} className="w-[62px] h-[98px]" />

                        <div className="flex-1 min-w-0 space-y-1.5">
                          <div className="flex items-center justify-between gap-2">
                            <div className="flex items-center gap-1.5">
                              <strong className="text-sm font-bold text-foreground num">{c.label}</strong>
                              {hasAI && (
                                <span
                                  className="inline-block h-2 w-2 rounded-full bg-emerald-400"
                                  title="Sudah dianalisis visual oleh AI"
                                />
                              )}
                            </div>

                            <button
                              type="button"
                              title={`Hapus ${c.label}`}
                              aria-label={`Hapus ${c.label}`}
                              onClick={(e) => {
                                e.stopPropagation();
                                handleDeleteClip(c);
                              }}
                              className="opacity-70 group-hover:opacity-100 rounded p-1 text-muted hover:bg-red-500/15 hover:text-red-300 transition-all cursor-pointer"
                            >
                              <Trash2 className="h-3.5 w-3.5" />
                            </button>
                          </div>

                          <div className="text-xs text-muted num">
                            {c.status === 'ready' ? `${fmtDuration(c.duration_sec)} · ` : ''}{modeLabel}
                          </div>

                          {c.status === 'failed' ? (
                            <p className="text-xs text-red-300 line-clamp-2">{c.error || 'Gagal memproses video.'}</p>
                          ) : (
                            <p className="text-xs text-secondary leading-snug line-clamp-2">
                              {visSummary}
                              {camNote ? ` · ${camNote}` : ''}
                            </p>
                          )}

                          {rejReason && (
                            <div className="rounded-md border border-amber/35 bg-amber/10 px-2.5 py-1 text-[11px] text-amber-200 leading-snug flex items-start gap-1.5">
                              <AlertTriangle className="h-3.5 w-3.5 text-amber shrink-0 mt-0.5" />
                              <span className="line-clamp-2">Disaring: {rejReason}</span>
                            </div>
                          )}
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </section>
          );
        })}
      </div>

      <Dialog open={Boolean(inspectedClip)} onOpenChange={(open) => !open && setInspectClipId(0)}>
        <DialogContent className="max-w-3xl">
          {inspectedClip && (() => {
            const tl = timelines[inspectedClip.id] || null;
            const rev = reviews[inspectedClip.id] || null;
            const segs = inspectedClip.transcript_segments || [];
            const currentEdits = txEdits[inspectedClip.id] ?? segs.map((s) => s.text);
            const txDirty = segs.some((s, idx) => currentEdits[idx] !== s.text);
            const mediaSrc = `/api/projects/${projectId}/clips/${inspectedClip.id}/media?rev=${inspectedClip.media_revision || 0}&gain=${inspectedClip.edit_gain_db || 0}`;

            return (
              <>
                <DialogHeader>
                  <DialogTitle className="num">
                    {inspectedClip.label} · {inspectedClip.original_name}
                  </DialogTitle>
                  <DialogDescription className="num">
                    {fmtDuration(inspectedClip.duration_sec)}
                    {inspectedClip.src_width ? ` · Asli ${inspectedClip.src_width}×${inspectedClip.src_height}` : ''}
                    {!inspectedClip.has_audio ? ' · Tanpa trek suara' : ''}
                  </DialogDescription>
                </DialogHeader>

                <div className="grid grid-cols-1 md:grid-cols-[220px_minmax(0,1fr)] gap-5 items-start max-h-[72vh] overflow-y-auto pr-1">
                  <div className="space-y-2 flex flex-col items-center">
                    <video
                      src={mediaSrc}
                      controls
                      playsInline
                      preload="metadata"
                      className="w-full max-w-[210px] rounded-md border border-border bg-black aspect-[9/16] object-cover"
                    />
                    {inspectedClip.has_card && (
                      <a
                        href={`/api/clips/${inspectedClip.id}/card?v=${inspectedClip.media_revision || 0}`}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="text-[11px] text-muted hover:text-amber transition-colors"
                      >
                        Lihat lembar 4 frame →
                      </a>
                    )}
                  </div>

                  <div className="space-y-4 min-w-0">
                    <div className="space-y-2 rounded-md border border-border bg-[#0F131B] p-3.5">
                      <h4 className="text-xs font-semibold text-foreground">Analisis Visual &amp; Kamera AI</h4>
                      {!tl && !rev ? (
                        <p className="text-xs text-muted">Menunggu hasil analisis visual dari AI.</p>
                      ) : (
                        <div className="space-y-1.5 text-xs text-secondary">
                          {(tl?.produk || rev?.produk) && (
                            <p><strong className="text-foreground">Produk:</strong> {tl?.produk || rev?.produk}</p>
                          )}
                          {tl?.gerakan_kamera && (
                            <p><strong className="text-foreground">Gerak Kamera:</strong> {tl.gerakan_kamera}</p>
                          )}
                          {tl?.teks_layar && (
                            <p><strong className="text-foreground">Teks Terbaca:</strong> {tl.teks_layar}</p>
                          )}
                          {tl?.timeline_visual?.length > 0 && (
                            <div className="pt-1 space-y-1 border-t border-border/70">
                              {tl.timeline_visual.map((ph, idx) => (
                                <div key={idx} className="text-[11.5px]">
                                  <span className="text-muted num">{fmtTime(ph.mulai)}–{fmtTime(ph.selesai)} · {ph.fase}: </span>
                                  <span className="text-foreground">{ph.ringkasan || '-'}</span>
                                </div>
                              ))}
                            </div>
                          )}
                          {rev?.potongan && ((rev.potongan.buang_awal || 0) > 0 || (rev.potongan.buang_akhir || 0) > 0) && (
                            <p className="text-[11.5px] text-amber-300">
                              Pangkas otomatis AI: awal {num2.format(rev.potongan.buang_awal || 0)} dtk, akhir {num2.format(rev.potongan.buang_akhir || 0)} dtk.
                            </p>
                          )}
                        </div>
                      )}
                    </div>

                    <div className="space-y-2.5 rounded-md border border-border bg-[#0F131B] p-3.5">
                      <div className="flex items-center justify-between gap-2">
                        <h4 className="text-xs font-semibold text-foreground">Suara &amp; Transkrip</h4>
                        {inspectedClip.has_audio && data?.stt_enabled && (
                          <Button
                            type="button"
                            variant="ghost"
                            size="xs"
                            onClick={() => handleRetryTranscript(inspectedClip)}
                          >
                            <RefreshCw className="h-3 w-3" />
                            <span>Transkrip Ulang</span>
                          </Button>
                        )}
                      </div>

                      {!data?.stt_enabled ? (
                        <p className="text-xs text-muted">STT tidak aktif; klip disusun dari visual timeline.</p>
                      ) : TRANSCRIPT_PENDING.includes(inspectedClip.transcript_status) ? (
                        <p className="text-xs text-amber">Sedang memproses transkrip suara…</p>
                      ) : !segs.length ? (
                        <p className="text-xs text-muted">
                          Tanpa narasi ucapan — AI menyusun klip ini berdasarkan visual &amp; gerakan kamera.
                        </p>
                      ) : (
                        <div className="space-y-2">
                          {segs.map((s, idx) => (
                            <div key={idx} className="flex items-center gap-2">
                              <span className="text-[11px] text-muted num w-11 shrink-0">{fmtTime(s.start)}</span>
                              <Input
                                value={currentEdits[idx] ?? ''}
                                maxLength={500}
                                onChange={(e) => {
                                  const val = e.target.value;
                                  setTxEdits((prev) => {
                                    const base = [...(prev[inspectedClip.id] ?? segs.map((x) => x.text))];
                                    base[idx] = val;
                                    return { ...prev, [inspectedClip.id]: base };
                                  });
                                }}
                                className="h-8 text-xs"
                              />
                            </div>
                          ))}
                          {txDirty && (
                            <div className="pt-1 flex justify-end">
                              <Button
                                type="button"
                                size="xs"
                                disabled={savingTx}
                                onClick={() => handleSaveTranscript(inspectedClip)}
                              >
                                {savingTx ? 'Menyimpan…' : 'Simpan Transkrip'}
                              </Button>
                            </div>
                          )}
                        </div>
                      )}
                    </div>
                  </div>
                </div>
              </>
            );
          })()}
        </DialogContent>
      </Dialog>
    </div>
  );
}
