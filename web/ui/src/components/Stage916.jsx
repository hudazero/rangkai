import React, { useEffect, useImperativeHandle, useRef, useState } from 'react';
import { Pause, Play } from 'lucide-react';
import { createTimelineStage } from '@/lib/timeline-player';
import { fmtClock } from '@/lib/format';
import { Slider } from '@/components/ui/slider';

export const Stage916 = React.forwardRef(function Stage916(
  {
    projectId,
    project,
    segments,
    draftKey,
    clipsMap,
    captions,
    subtitlesOn,
    safeZoneOn,
    onPlayState,
  },
  ref,
) {
  const hostRef = useRef(null);
  const playerRef = useRef(null);
  const prevDraftKeyRef = useRef('');
  const [st, setSt] = useState({
    playing: false,
    frame: 0,
    totalFrames: 0,
    timeSec: 0,
    totalSec: 0,
    segmentIndex: 0,
    statusText: '',
    statusKind: '',
  });

  useEffect(() => {
    const instance = createTimelineStage(projectId, {
      onState: (nextState) => {
        setSt(nextState);
        if (onPlayState) onPlayState(nextState);
      },
    });
    playerRef.current = instance;
    if (hostRef.current) {
      hostRef.current.replaceChildren(instance.stage);
    }
    return () => {
      instance.dispose();
      playerRef.current = null;
    };
  }, [projectId]);

  useEffect(() => {
    const pl = playerRef.current;
    if (!pl) return;
    pl.captions(captions || {});
  }, [captions]);

  useEffect(() => {
    const pl = playerRef.current;
    if (!pl) return;
    pl.showSubtitles(Boolean(subtitlesOn));
  }, [subtitlesOn]);

  useEffect(() => {
    const pl = playerRef.current;
    if (!pl || !project) return;
    pl.setWatermark(project);
  }, [
    project?.watermark_kind,
    project?.watermark_text,
    project?.watermark_pos,
    project?.watermark_opacity,
    project?.watermark_logo_rev,
  ]);

  useEffect(() => {
    const pl = playerRef.current;
    if (!pl || !project) return;
    if (!segments?.length || segments.some((s) => !clipsMap.has(s.clip_id))) {
      pl.clear();
      return;
    }
    const switchedDraft = prevDraftKeyRef.current !== draftKey;
    prevDraftKeyRef.current = draftKey;
    const targetFrame = switchedDraft ? 0 : pl.frame();
    const keepPlay = switchedDraft ? false : pl.playing();
    pl.set(segments, project, clipsMap, targetFrame, keepPlay);
  }, [draftKey, segments, project?.width, project?.height, project?.fps, clipsMap]);

  useImperativeHandle(ref, () => ({
    toggle: () => playerRef.current?.toggle(),
    pause: () => playerRef.current?.pause(),
    seekSec: (sec) => playerRef.current?.seekSec(sec),
    seekFrame: (fr) => playerRef.current?.seekFrame(fr),
    jumpSegment: (idx) => playerRef.current?.jumpSegment(idx),
  }));

  const isVertical = (project?.height || 1920) >= (project?.width || 1080);

  return (
    <div className="flex flex-col justify-between h-full gap-3">
      <div className="flex-1 flex items-center justify-center bg-[#090B0E] rounded-md border border-border/80 py-2 px-3 min-h-[270px]">
        <div
          className="relative overflow-hidden rounded-md shadow-2xl border border-border-strong/70 bg-black"
          style={{
            aspectRatio: `${project?.width || 1080} / ${project?.height || 1920}`,
            height: isVertical ? '276px' : 'auto',
            width: isVertical ? 'auto' : '100%',
            maxWidth: '100%',
          }}
        >
          <div ref={hostRef} className="h-full w-full" />
          {safeZoneOn && isVertical && (
            <div
              className="pointer-events-none absolute inset-x-2.5 top-3 bottom-[14%] z-10 rounded-[4px] border border-dashed border-red-400/75"
              title="Batas aman UI TikTok / Reels / Shopee Video"
            />
          )}
        </div>
      </div>

      <div className="flex items-center gap-3 px-0.5">
        <button
          type="button"
          onClick={() => playerRef.current?.toggle()}
          disabled={!st.totalFrames}
          aria-label={st.playing ? 'Jeda pratinjau' : 'Putar pratinjau'}
          className="flex h-7 w-7 shrink-0 items-center justify-center rounded-md bg-raised border border-border text-foreground hover:border-amber hover:text-amber disabled:opacity-40 transition-colors cursor-pointer"
        >
          {st.playing ? <Pause className="h-3.5 w-3.5" /> : <Play className="h-3.5 w-3.5 ml-0.5" />}
        </button>

        <Slider
          min={0}
          max={Math.max(1, st.totalFrames - 1)}
          step={1}
          value={[Math.min(st.frame, Math.max(0, st.totalFrames - 1))]}
          disabled={!st.totalFrames}
          aria-label="Posisi waktu video"
          onValueChange={([val]) => playerRef.current?.seekFrame(val)}
          className="flex-1"
        />

        <span className="text-[11.5px] text-secondary num shrink-0">
          {fmtClock(st.timeSec)} / {fmtClock(st.totalSec)}
        </span>
      </div>
    </div>
  );
});
