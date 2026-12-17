import React, { useCallback, useEffect, useRef, useState } from 'react';
import { AlertCircle } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '@/lib/api';
import { TRANSCRIPT_PENDING } from '@/lib/format';
import { ClipsTab } from './ClipsTab';
import { MatrixTab } from './MatrixTab';
import { OutputsTab } from './OutputsTab';

export function ProjectWorkspace({
  projectId,
  activeTab,
  explicitTab,
  onProjectLoaded,
  onNavigate,
}) {
  const [data, setData] = useState(null);
  const [loadError, setLoadError] = useState('');
  const [composing, setComposing] = useState(false);
  const [startingAI, setStartingAI] = useState(false);
  const [stoppingAI, setStoppingAI] = useState(false);
  const [renderingBatch, setRenderingBatch] = useState(false);
  const [uploadingMap, setUploadingMap] = useState({});
  const [selectedIds, setSelectedIds] = useState(() => new Set());
  const [subtitlesOn, setSubtitlesOn] = useState(true);

  const subsLoadedRef = useRef(false);
  const selectedSigRef = useRef('');
  const prevPipelineRunningRef = useRef(false);
  const autoRoutedTabRef = useRef(false);
  const refreshSeqRef = useRef(0);
  const timerRef = useRef(null);

  useEffect(() => {
    setData(null);
    setLoadError('');
    setSelectedIds(new Set());
    subsLoadedRef.current = false;
    selectedSigRef.current = '';
    prevPipelineRunningRef.current = false;
    autoRoutedTabRef.current = false;
  }, [projectId]);

  const fetchProject = useCallback(async () => {
    clearTimeout(timerRef.current);
    const mySeq = ++refreshSeqRef.current;
    try {
      const fresh = await api('GET', `/api/projects/${projectId}`);
      if (mySeq !== refreshSeqRef.current) return null;
      setData(fresh);
      setLoadError('');
      if (fresh?.project) {
        document.title = `${fresh.project.name} — Rangkai`;
        const readyClips = (fresh.clips || []).filter((c) => c.status === 'ready').length;
        onProjectLoaded(fresh.project, {
          clips: readyClips || (fresh.clips || []).length,
          drafts: fresh.drafts?.length || 0,
          outputs: fresh.outputs?.length || 0,
        });
      }
      return fresh;
    } catch (err) {
      if (mySeq !== refreshSeqRef.current) return null;
      setLoadError(err.message);
      return null;
    }
  }, [projectId, onProjectLoaded]);

  useEffect(() => {
    let cancelled = false;

    async function loop() {
      const fresh = await fetchProject();
      if (cancelled) return;
      const busy = fresh && (
        Object.keys(uploadingMap).length > 0
        || (fresh.clips || []).some((c) => c.status !== 'ready' && c.status !== 'failed')
        || (fresh.stt_enabled && (fresh.clips || []).some((c) => c.status === 'ready' && c.has_audio && ['queued', 'processing'].includes(c.transcript_status)))
        || (fresh.outputs || []).some((o) => o.status === 'queued' || o.status === 'rendering')
        || Boolean(fresh.ai_vision?.waiting?.length)
        || Boolean(fresh.ai_pipeline?.running)
        || Boolean(fresh.matrix_composing)
        || composing
      );
      timerRef.current = setTimeout(loop, busy ? 1200 : 5000);
    }

    loop();
    return () => {
      cancelled = true;
      clearTimeout(timerRef.current);
    };
  }, [fetchProject, composing, Object.keys(uploadingMap).length]);

  useEffect(() => {
    if (!data) return;

    if (!subsLoadedRef.current) {
      subsLoadedRef.current = true;
      let stored = null;
      try {
        stored = localStorage.getItem(`rangkai:subtitles:${projectId}`);
      } catch {}
      setSubtitlesOn(stored != null ? stored === '1' : Boolean(data.stt_enabled));
    }

    const drafts = data.drafts || [];
    const liveIds = new Set(drafts.map((d) => d.draft_id));
    const sig = data.matrix_brief?.clip_sig || (drafts.length ? `drafts-${drafts.length}` : '');

    setSelectedIds((prev) => {
      if (drafts.length > 0 && selectedSigRef.current !== sig) {
        selectedSigRef.current = sig;
        const recs = drafts.filter((d) => d.recommended).map((d) => d.draft_id);
        return new Set(recs.length ? recs : [drafts[0].draft_id]);
      }
      const next = new Set([...prev].filter((id) => liveIds.has(id)));
      return next.size === prev.size ? prev : next;
    });

    if (!explicitTab && !autoRoutedTabRef.current) {
      autoRoutedTabRef.current = true;
      if (drafts.length === 0) {
        onNavigate(`#/p/${projectId}?tab=clips`, true);
      }
    }
  }, [data, explicitTab, projectId, onNavigate]);

  const runCompose = useCallback(async (instructionText = '', isAuto = false) => {
    if (composing) return;
    setComposing(true);
    try {
      await api('POST', `/api/projects/${projectId}/drafts/compose`, {
        instruction: instructionText || '',
      });
      selectedSigRef.current = '';
      if (!isAuto) toast.success('Formula & Matrix AI berhasil diperbarui.');
      await fetchProject();
    } catch (err) {
      if (err.status === 409) {
        if (!isAuto) toast.warning(err.message);
      } else {
        toast.error(err.message);
      }
    } finally {
      setComposing(false);
    }
  }, [composing, projectId, fetchProject]);

  const handleStartAI = useCallback(async (instructionText = '') => {
    if (startingAI) return;
    setStartingAI(true);
    try {
      const res = await api('POST', `/api/projects/${projectId}/ai/start`, {
        instruction: instructionText || '',
      });
      if (res?.started) {
        prevPipelineRunningRef.current = true;
        toast.success('Proses AI dimulai.');
      }
      await fetchProject();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setStartingAI(false);
    }
  }, [startingAI, projectId, fetchProject]);

  const handleStopAI = useCallback(async () => {
    if (stoppingAI) return;
    setStoppingAI(true);
    try {
      await api('POST', `/api/projects/${projectId}/ai/stop`, {});
      prevPipelineRunningRef.current = false;
      toast.info('Proses AI dihentikan.');
      await fetchProject();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setStoppingAI(false);
    }
  }, [stoppingAI, projectId, fetchProject]);

  useEffect(() => {
    if (!data) return;
    const runningNow = Boolean(data.ai_pipeline?.running);
    if (prevPipelineRunningRef.current && !runningNow) {
      if (data.ai_pipeline?.error) {
        toast.error(data.ai_pipeline.error);
      } else if ((data.drafts?.length || 0) > 0 || (data.matrix_brief?.ditolak?.length || 0) > 0) {
        toast.success('Proses AI selesai dan Matrix AI siap.');
      }
    }
    prevPipelineRunningRef.current = runningNow;
  }, [data]);

  function handleToggleSubtitles(val) {
    const on = Boolean(data?.stt_enabled && val);
    setSubtitlesOn(on);
    try {
      localStorage.setItem(`rangkai:subtitles:${projectId}`, on ? '1' : '0');
    } catch {}
  }

  function handleToggleSelect(draftId, checked) {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (checked) next.add(draftId);
      else next.delete(draftId);
      return next;
    });
  }

  function handleSelectRecommended() {
    const drafts = data?.drafts || [];
    if (!drafts.length) return;
    const recs = drafts.filter((d) => d.recommended).map((d) => d.draft_id);
    setSelectedIds(new Set(recs.length ? recs : [drafts[0].draft_id]));
  }

  function handleSelectAll() {
    setSelectedIds(new Set((data?.drafts || []).map((d) => d.draft_id)));
  }

  function handleClearSelection() {
    setSelectedIds(new Set());
  }

  async function handleRenderBatch() {
    const drafts = data?.drafts || [];
    const refs = drafts
      .filter((d) => selectedIds.has(d.draft_id))
      .map((d) => ({ draft_id: d.draft_id, revision: d.revision }));
    if (!refs.length || renderingBatch) return;
    setRenderingBatch(true);
    try {
      const res = await api('POST', `/api/projects/${projectId}/drafts/render-batch`, {
        drafts: refs,
        subtitles: Boolean(data?.stt_enabled && subtitlesOn),
      });
      const msg = res.queued > 0
        ? `${res.queued} video masuk antrean render${res.existing > 0 ? ` (${res.existing} sudah tersedia)` : ''}.`
        : `${res.existing} video sudah tersedia di Hasil Render.`;
      toast.success(msg);
      await fetchProject();
      onNavigate(`#/p/${projectId}?tab=outputs`);
    } catch (err) {
      toast.error(err.message);
    } finally {
      setRenderingBatch(false);
    }
  }

  if (loadError && !data) {
    return (
      <div className="flex-1 p-8 flex items-center justify-center">
        <div className="rounded-lg border border-red-500/35 bg-card p-6 max-w-md text-center space-y-3">
          <AlertCircle className="h-7 w-7 text-red-400 mx-auto" />
          <p className="text-sm text-red-200">{loadError}</p>
          <button
            type="button"
            onClick={() => onNavigate('#/')}
            className="text-xs text-amber hover:underline cursor-pointer"
          >
            ← Kembali ke Semua Proyek
          </button>
        </div>
      </div>
    );
  }

  if (!data) {
    return (
      <div className="flex-1 p-8 flex items-center justify-center text-sm text-muted">
        Memuat studio proyek…
      </div>
    );
  }

  return (
    <div className="flex-1 flex flex-col min-w-0">
      {data.queue_paused && (
        <div
          role="alert"
          className="border-b border-amber/40 bg-amber/10 px-6 py-2 text-xs text-amber-200"
        >
          {data.queue_paused}
        </div>
      )}

      {activeTab === 'clips' && (
        <ClipsTab
          projectId={projectId}
          data={data}
          composing={composing}
          startingAI={startingAI}
          stoppingAI={stoppingAI}
          onStartAI={handleStartAI}
          onStopAI={handleStopAI}
          uploadingMap={uploadingMap}
          setUploadingMap={setUploadingMap}
          onRefresh={fetchProject}
          onNavigate={onNavigate}
        />
      )}

      {activeTab === 'matrix' && (
        <MatrixTab
          projectId={projectId}
          data={data}
          selectedIds={selectedIds}
          onToggleSelect={handleToggleSelect}
          onSelectRecommended={handleSelectRecommended}
          onSelectAll={handleSelectAll}
          onClearSelection={handleClearSelection}
          subtitlesOn={Boolean(data.stt_enabled && subtitlesOn)}
          onToggleSubtitles={handleToggleSubtitles}
          composing={composing}
          startingAI={startingAI}
          stoppingAI={stoppingAI}
          onStartAI={handleStartAI}
          onStopAI={handleStopAI}
          onRecompose={(inst) => runCompose(inst, false)}
          renderingBatch={renderingBatch}
          onRenderBatch={handleRenderBatch}
          onRefresh={fetchProject}
          onNavigate={onNavigate}
        />
      )}

      {activeTab === 'outputs' && (
        <OutputsTab
          projectId={projectId}
          data={data}
          onRefresh={fetchProject}
          onNavigate={onNavigate}
        />
      )}
    </div>
  );
}
