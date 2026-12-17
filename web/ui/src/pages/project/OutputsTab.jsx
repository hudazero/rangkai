import React, { useMemo, useState } from 'react';
import {
  ArrowLeft,
  Copy,
  Download,
  Loader2,
  Trash2,
  XCircle,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '@/lib/api';
import { formatBrandCaption } from '@/lib/branding';
import { TRANSCRIPT_PENDING, fmtDuration, fmtSize, formatDraftComboCode, stripComboPrefix } from '@/lib/format';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';

function resolveOutputMeta(output, drafts, clipsMap) {
  const m = String(output.label || '').match(/^D(\d+)-v(\d+)/);
  if (m) {
    const d = (drafts || []).find((x) => x.draft_id === Number(m[1]));
    if (d) {
      const code = formatDraftComboCode(d, clipsMap) || d.name;
      return { code, title: stripComboPrefix(d.name), sub: output.label, draft: d };
    }
  }
  const directLabels = [output.hook_clip_id, output.body_clip_id, output.cta_clip_id]
    .filter(Boolean)
    .map((cid) => clipsMap.get(cid)?.label)
    .filter(Boolean);
  if (directLabels.length > 0) {
    const joined = directLabels.join(' · ');
    return { code: joined, title: `Kombinasi ${joined}`, sub: output.label, draft: null };
  }
  if (m) {
    return {
      code: `Hasil #${output.id}`,
      title: `Draf #${m[1]} · Revisi ${m[2]}`,
      sub: output.label,
      draft: null,
    };
  }
  return { code: output.label, title: output.label, sub: '', draft: null };
}

export function OutputsTab({ projectId, data, onRefresh, onNavigate }) {
  const [filter, setFilter] = useState('all');
  const [deletingId, setDeletingId] = useState(0);

  const outputs = useMemo(
    () => [...(data?.outputs || [])].sort((a, b) => b.id - a.id),
    [data?.outputs],
  );
  const drafts = data?.drafts || [];
  const clips = data?.clips || [];
  const clipsMap = useMemo(() => new Map(clips.map((c) => [c.id, c])), [clips]);

  const doneOutputs = useMemo(() => outputs.filter((o) => o.status === 'done'), [outputs]);
  const busyOutputs = useMemo(
    () => outputs.filter((o) => o.status === 'queued' || o.status === 'rendering'),
    [outputs],
  );
  const totalBytes = useMemo(
    () => doneOutputs.reduce((sum, o) => sum + (Number(o.size_bytes) || 0), 0),
    [doneOutputs],
  );

  const filtered = useMemo(() => {
    if (filter === 'done') return doneOutputs;
    if (filter === 'busy') return busyOutputs;
    return outputs;
  }, [outputs, doneOutputs, busyOutputs, filter]);

  function waitingTranscript(o) {
    if (!o.subtitles || o.status !== 'queued') return false;
    const ids = [o.hook_clip_id, o.body_clip_id, o.cta_clip_id].filter(Boolean);
    const targetClips = ids.length
      ? clips.filter((c) => ids.includes(c.id))
      : clips.filter((c) => c.status === 'ready' && c.has_audio);
    return targetClips.some((c) => TRANSCRIPT_PENDING.includes(c.transcript_status));
  }

  async function handleDelete(o, displayName) {
    if (deletingId) return;
    if (!window.confirm(`Hapus hasil render "${displayName}"? File MP4 akan dihapus dari server.`)) return;
    setDeletingId(o.id);
    try {
      await api('DELETE', `/api/outputs/${o.id}`);
      toast.success('Video hasil render dihapus.');
      onRefresh();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setDeletingId(0);
    }
  }

  function handleCopyCaption(draft) {
    const baseCaption = (draft && data?.matrix_brief?.naskah_kombinasi?.[draft.combo_key]?.caption)
      || data?.matrix_brief?.caption_utama
      || '';
    const full = formatBrandCaption(baseCaption, data?.project);
    if (!full) {
      toast.info('Belum ada caption pada kombinasi ini.');
      return;
    }
    navigator.clipboard?.writeText(full).then(
      () => toast.success('Caption disalin.'),
      () => toast.error('Gagal menyalin caption.'),
    );
  }

  return (
    <div className="flex-1 flex flex-col min-w-0">
      <header className="border-b border-border px-6 py-4 bg-card/30 space-y-3">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div>
            <h1 className="text-lg font-semibold tracking-tight text-foreground">
              Hasil Render <span className="text-muted font-normal">·</span> {data?.project?.name}
            </h1>
            <p className="text-xs text-secondary num mt-0.5">
              {doneOutputs.length} video selesai
              {busyOutputs.length > 0 ? ` · ${busyOutputs.length} sedang diproses` : ''}
              {totalBytes > 0 ? ` · Total ${fmtSize(totalBytes)}` : ''}
            </p>
          </div>
        </div>

        <div className="flex flex-wrap items-center justify-between gap-3">
          <Tabs value={filter} onValueChange={setFilter}>
            <TabsList>
              <TabsTrigger value="all" className="num">Semua ({outputs.length})</TabsTrigger>
              <TabsTrigger value="done" className="num">Selesai ({doneOutputs.length})</TabsTrigger>
              <TabsTrigger value="busy" className="num">Proses ({busyOutputs.length})</TabsTrigger>
            </TabsList>
          </Tabs>

          <div className="flex flex-wrap items-center gap-2.5">
            <Button
              type="button"
              variant="secondary"
              size="sm"
              onClick={() => onNavigate(`#/p/${projectId}?tab=matrix`)}
            >
              <ArrowLeft className="h-3.5 w-3.5" />
              <span>Kembali ke Matrix AI</span>
            </Button>

            {doneOutputs.length > 0 ? (
              <Button asChild size="sm">
                <a href={`/api/projects/${projectId}/download.zip`}>
                  <Download className="h-3.5 w-3.5" />
                  <span className="num">Unduh Semua ZIP ({doneOutputs.length} MP4)</span>
                </a>
              </Button>
            ) : (
              <Button type="button" size="sm" disabled>
                <Download className="h-3.5 w-3.5" />
                <span>Unduh Semua ZIP (0)</span>
              </Button>
            )}
          </div>
        </div>
      </header>

      <div className="p-6">
        {filtered.length === 0 ? (
          <div className="rounded-lg border border-border bg-card p-10 text-center space-y-2.5">
            <p className="text-sm text-secondary">
              {outputs.length === 0
                ? 'Belum ada video hasil render pada proyek ini.'
                : 'Tidak ada video pada filter ini.'}
            </p>
            {outputs.length === 0 && (
              <Button
                type="button"
                size="sm"
                onClick={() => onNavigate(`#/p/${projectId}?tab=matrix`)}
              >
                Pilih Formula di Matrix AI
              </Button>
            )}
          </div>
        ) : (
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 2xl:grid-cols-4 gap-5">
            {filtered.map((o) => {
              const { code, title, draft } = resolveOutputMeta(o, drafts, clipsMap);
              const hasWM = /-W[0-9a-f]{8}/.test(o.label || '');
              const waitTx = waitingTranscript(o);
              const isBusy = o.status === 'queued' || o.status === 'rendering';
              const specParts = [
                fmtDuration(o.duration_sec),
                fmtSize(o.size_bytes),
                o.subtitles ? 'SUB' : '',
                hasWM ? 'WM' : '',
              ].filter(Boolean);

              return (
                <article
                  key={o.id}
                  className="flex flex-col rounded-lg border border-border bg-card overflow-hidden"
                >
                  <div className="flex items-center justify-between gap-2 border-b border-border px-3.5 py-2.5">
                    <span className="truncate text-xs font-semibold text-secondary num" title={o.label}>
                      {code}
                    </span>
                    <div className="flex items-center gap-1.5 shrink-0">
                      <Badge
                        variant={
                          o.status === 'done'
                            ? 'success'
                            : o.status === 'failed'
                              ? 'destructive'
                              : 'warning'
                        }
                      >
                        {o.status === 'done'
                          ? 'Selesai'
                          : o.status === 'rendering'
                            ? 'Dirender'
                            : o.status === 'queued'
                              ? 'Antri'
                              : 'Gagal'}
                      </Badge>
                      <button
                        type="button"
                        disabled={deletingId === o.id}
                        onClick={() => handleDelete(o, title)}
                        title="Hapus output"
                        aria-label={`Hapus ${title}`}
                        className="rounded p-1 text-muted hover:bg-red-500/15 hover:text-red-300 transition-colors cursor-pointer"
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </button>
                    </div>
                  </div>

                  <div className="p-3.5 pb-2">
                    <div className="relative w-full aspect-[9/16] max-h-[340px] mx-auto rounded-md overflow-hidden bg-[#0A0D12] border border-border/80 flex items-center justify-center">
                      {o.status === 'done' ? (
                        <video
                          src={`/api/outputs/${o.id}/file?v=${encodeURIComponent(o.updated_at || o.id)}#t=0.1`}
                          controls
                          playsInline
                          preload="metadata"
                          className="h-full w-full object-cover"
                        />
                      ) : o.status === 'failed' ? (
                        <div className="p-4 text-center space-y-2">
                          <XCircle className="h-7 w-7 text-red-400 mx-auto" />
                          <p className="text-xs text-red-300 line-clamp-3">{o.error || 'Gagal merender video.'}</p>
                        </div>
                      ) : (
                        <div className="w-full px-6 text-center space-y-3">
                          <div className="text-xs font-semibold text-foreground">
                            {waitTx
                              ? 'Menunggu transkrip…'
                              : o.status === 'rendering'
                                ? 'Dirender FFmpeg…'
                                : 'Menunggu antrean…'}
                          </div>
                          <div className="h-1.5 w-full overflow-hidden rounded-full bg-raised">
                            <div
                              className="h-full bg-amber rounded-full animate-pulse"
                              style={{ width: o.status === 'rendering' ? '68%' : '28%' }}
                            />
                          </div>
                          <div className="inline-flex items-center gap-1.5 text-[11px] text-muted">
                            <Loader2 className="h-3.5 w-3.5 animate-spin text-amber" />
                            <span>Memproses H.264 MP4…</span>
                          </div>
                        </div>
                      )}
                    </div>
                  </div>

                  <div className="px-3.5 pb-3 space-y-2.5 flex-1 flex flex-col justify-between">
                    <div>
                      <div className="truncate text-xs font-semibold text-foreground" title={title}>
                        {title}
                      </div>
                      <div className="text-[11px] text-muted num mt-0.5">
                        {isBusy ? 'FFmpeg H.264' : (specParts.join(' · ') || '-')}
                      </div>
                    </div>

                    <div className="grid grid-cols-2 gap-2 pt-1">
                      <Button
                        type="button"
                        variant="secondary"
                        size="xs"
                        disabled={isBusy}
                        onClick={() => handleCopyCaption(draft)}
                      >
                        <Copy className="h-3 w-3" />
                        <span>Salin Caption</span>
                      </Button>

                      {o.status === 'done' ? (
                        <Button asChild variant="secondary" size="xs">
                          <a href={`/api/outputs/${o.id}/file?download=1`} download={o.filename}>
                            <Download className="h-3 w-3" />
                            <span>Unduh MP4</span>
                          </a>
                        </Button>
                      ) : (
                        <Button type="button" variant="secondary" size="xs" disabled>
                          <Download className="h-3 w-3" />
                          <span>Unduh MP4</span>
                        </Button>
                      )}
                    </div>
                  </div>
                </article>
              );
            })}
          </div>
        )}
      </div>
    </div>
  );
}
