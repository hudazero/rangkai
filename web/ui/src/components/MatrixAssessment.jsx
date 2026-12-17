import React from 'react';
import { cn } from '@/lib/utils';

const DIMENSIONS = [
  { key: 'visual', label: 'Visual', hint: 'Kesinambungan gambar' },
  { key: 'ucapan', label: 'Ucapan', hint: 'Kesinambungan ucapan' },
  { key: 'produk', label: 'Produk', hint: 'Konsistensi produk' },
  { key: 'cerita', label: 'Cerita', hint: 'Kesinambungan cerita' },
  { key: 'potongan', label: 'Potongan', hint: 'Kualitas titik potong' },
];

export function confidenceLevel(value) {
  if (typeof value !== 'number') return null;
  if (value >= 75) return { label: 'Tinggi', tone: 'bg-emerald-400' };
  if (value >= 50) return { label: 'Sedang', tone: 'bg-amber' };
  return { label: 'Rendah', tone: 'bg-red-400' };
}

function barTone(value) {
  if (value >= 80) return 'bg-emerald-400';
  if (value >= 60) return 'bg-amber';
  return 'bg-red-400';
}

export function ConfidenceDot({ assessment, className }) {
  const level = confidenceLevel(assessment?.keyakinan);
  if (!level) return null;
  return (
    <span
      title={`Keyakinan ${level.label} (${assessment.keyakinan})`}
      aria-label={`Keyakinan ${level.label}`}
      className={cn('inline-block h-1.5 w-1.5 shrink-0 rounded-full', level.tone, className)}
    />
  );
}

export function AssessmentStrip({ assessment }) {
  if (!assessment) return null;
  const level = confidenceLevel(assessment.keyakinan);
  const ratings = assessment.nilai || {};

  if (!assessment.dinilai_ai) {
    return (
      <div className="flex items-center gap-2 rounded-md border border-border bg-[#111621] px-2.5 py-2 text-[11px] text-muted">
        <ConfidenceDot assessment={assessment} />
        <span>
          Belum dinilai AI satu per satu
          {level ? ` · keyakinan ${level.label.toLowerCase()} (${assessment.keyakinan})` : ''}
        </span>
      </div>
    );
  }

  return (
    <div className="grid grid-cols-6 gap-2 rounded-md border border-border bg-[#111621] px-2.5 py-2">
      <div className="min-w-0" title="Kelengkapan bukti penilaian">
        <div className="text-[10.5px] text-muted">Keyakinan</div>
        <div className="mt-1 flex items-center gap-1.5 text-xs font-semibold text-foreground num">
          <ConfidenceDot assessment={assessment} />
          {assessment.keyakinan}
        </div>
      </div>
      {DIMENSIONS.map((dim) => {
        const value = ratings[dim.key];
        const notApplicable = dim.key === 'ucapan' && assessment.ucapan_tidak_berlaku;
        const hasValue = typeof value === 'number';
        const title = notApplicable
          ? `${dim.hint}: tidak berlaku, semua klip tanpa narasi`
          : `${dim.hint}: ${hasValue ? value : 'tidak dinilai'}`;
        return (
          <div key={dim.key} className="min-w-0" title={title}>
            <div className="text-[10.5px] text-muted">{dim.label}</div>
            <div className="mt-1 flex items-center gap-1.5">
              <span className={cn('w-6 shrink-0 text-xs font-semibold num', hasValue ? 'text-foreground' : 'text-muted')}>
                {notApplicable ? 'n/a' : hasValue ? value : '–'}
              </span>
              <div className="h-1 min-w-0 flex-1 overflow-hidden rounded-full bg-[#1E2533]">
                {hasValue && !notApplicable && (
                  <div className={cn('h-full rounded-full', barTone(value))} style={{ width: `${value}%` }} />
                )}
              </div>
            </div>
          </div>
        );
      })}
    </div>
  );
}
