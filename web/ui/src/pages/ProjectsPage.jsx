import React, { useEffect, useMemo, useRef, useState } from 'react';
import { ArrowRight, Film, Plus, Search } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '@/lib/api';
import { aspectName, fmtDate } from '@/lib/format';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';

const PRESETS = [
  { key: '0', short: '9:16', sub: 'Vertikal', w: 1080, h: 1920 },
  { key: '1', short: '4:5', sub: 'Potret', w: 1080, h: 1350 },
  { key: '2', short: '1:1', sub: 'Persegi', w: 1080, h: 1080 },
  { key: '3', short: '16:9', sub: 'Lanskap', w: 1920, h: 1080 },
];

export function ProjectsPage({ projects, loading, focusNew, onNavigate, onReloadGlobal }) {
  const [query, setQuery] = useState('');
  const [name, setName] = useState('');
  const [presetIdx, setPresetIdx] = useState('0');
  const [fps, setFps] = useState('30');
  const [trimSilence, setTrimSilence] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const nameInputRef = useRef(null);

  useEffect(() => {
    document.title = 'Semua Proyek — Rangkai';
  }, []);

  useEffect(() => {
    if (focusNew) {
      nameInputRef.current?.focus();
    }
  }, [focusNew]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return projects;
    return projects.filter((p) => (p.name || '').toLowerCase().includes(q));
  }, [projects, query]);

  async function handleCreate(e) {
    e.preventDefault();
    const trimmed = name.trim();
    if (!trimmed) {
      toast.error('Nama proyek wajib diisi.');
      nameInputRef.current?.focus();
      return;
    }
    const preset = PRESETS[Number(presetIdx)] || PRESETS[0];
    setSubmitting(true);
    try {
      const created = await api('POST', '/api/projects', {
        name: trimmed,
        width: preset.w,
        height: preset.h,
        fps: Number(fps) || 30,
        trim_silence: trimSilence,
      });
      if (onReloadGlobal) onReloadGlobal();
      onNavigate(`#/p/${created.id}?tab=clips`);
    } catch (err) {
      toast.error(err.message);
      setSubmitting(false);
    }
  }

  return (
    <div className="flex-1 flex flex-col min-w-0">
      <header className="flex flex-wrap items-center justify-between gap-4 border-b border-border px-6 py-4 bg-background/80">
        <div>
          <h1 className="text-lg font-semibold tracking-tight text-foreground">Semua Proyek</h1>
          <p className="text-xs text-muted">Pilih proyek aktif untuk merangkai kombinasi atau buat proyek baru.</p>
        </div>

        <div className="flex items-center gap-3">
          <div className="relative w-56 sm:w-64">
            <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted" />
            <Input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Cari proyek..."
              className="pl-8 h-8 text-xs"
            />
          </div>
          <Button
            type="button"
            size="sm"
            onClick={() => nameInputRef.current?.focus()}
          >
            <Plus className="h-3.5 w-3.5" />
            <span>Proyek Baru</span>
          </Button>
        </div>
      </header>

      <div className="p-6 grid grid-cols-1 xl:grid-cols-12 gap-6 items-start">
        <section className="xl:col-span-7 rounded-lg border border-border bg-card overflow-hidden">
          <div className="flex items-center justify-between border-b border-border px-5 py-3.5">
            <h2 className="text-sm font-semibold text-foreground">
              Proyek Aktif <span className="text-muted font-normal num">({filtered.length})</span>
            </h2>
          </div>

          {loading ? (
            <div className="p-8 text-center text-sm text-muted">Memuat daftar proyek…</div>
          ) : filtered.length === 0 ? (
            <div className="p-8 text-center space-y-2">
              <p className="text-sm text-secondary">
                {query ? 'Tidak ada proyek yang cocok dengan pencarian.' : 'Belum ada proyek video.'}
              </p>
              <p className="text-xs text-muted">Isi form Buat Proyek Baru di sebelah kanan untuk memulai.</p>
            </div>
          ) : (
            <div className="divide-y divide-border">
              {filtered.map((p) => {
                const ratio = aspectName(p.width, p.height);
                return (
                  <div
                    key={p.id}
                    onClick={() => onNavigate(`#/p/${p.id}`)}
                    className="group flex items-center justify-between gap-4 px-5 py-3.5 hover:bg-raised/60 transition-colors cursor-pointer"
                  >
                    <div className="flex items-center gap-3.5 min-w-0">
                      <div className="flex h-14 w-10 shrink-0 flex-col items-center justify-center rounded-md border border-border-strong bg-[#0E121A] text-amber/90">
                        <Film className="h-4 w-4" />
                        <span className="mt-1 text-[9px] font-semibold text-muted num">{ratio}</span>
                      </div>
                      <div className="min-w-0 space-y-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="truncate text-sm font-semibold text-foreground group-hover:text-amber transition-colors">
                            {p.name}
                          </span>
                          <Badge variant="default">
                            {ratio} · {p.fps} fps
                          </Badge>
                        </div>
                        <div className="text-xs text-secondary num">
                          {p.width}×{p.height} · {p.trim_silence ? 'Pangkas jeda aktif' : 'Tanpa pangkas jeda'}
                        </div>
                        {p.created_at && (
                          <div className="text-[11px] text-muted">{fmtDate(p.created_at)}</div>
                        )}
                      </div>
                    </div>

                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      className="shrink-0"
                      onClick={(e) => {
                        e.stopPropagation();
                        onNavigate(`#/p/${p.id}`);
                      }}
                    >
                      <span>Buka Studio</span>
                      <ArrowRight className="h-3.5 w-3.5" />
                    </Button>
                  </div>
                );
              })}
            </div>
          )}
        </section>

        <section className="xl:col-span-5 rounded-lg border border-border bg-card p-5">
          <div className="mb-4 space-y-1">
            <h2 className="text-sm font-semibold text-foreground">Buat Proyek Baru</h2>
            <p className="text-xs text-muted">Atur format dan frame rate output video.</p>
          </div>

          <form onSubmit={handleCreate} className="space-y-4">
            <label className="block space-y-1.5">
              <span className="text-xs font-medium text-secondary">Nama Proyek</span>
              <Input
                ref={nameInputRef}
                value={name}
                onChange={(e) => setName(e.target.value)}
                maxLength={100}
                placeholder="Mis. Kampanye Teh DetoGreen Batch 2"
                required
              />
            </label>

            <div className="space-y-1.5">
              <span className="block text-xs font-medium text-secondary">Format Output</span>
              <div className="grid grid-cols-4 gap-2">
                {PRESETS.map((pr) => {
                  const active = presetIdx === pr.key;
                  return (
                    <button
                      key={pr.key}
                      type="button"
                      onClick={() => setPresetIdx(pr.key)}
                      className={cn(
                        'flex flex-col items-center justify-center rounded-md border py-2 px-1.5 text-center transition-colors cursor-pointer',
                        active
                          ? 'border-amber bg-amber/10 text-foreground'
                          : 'border-border bg-[#0F131B] text-secondary hover:border-border-strong',
                      )}
                    >
                      <span className={cn('text-xs font-semibold num', active && 'text-amber')}>{pr.short}</span>
                      <span className="text-[10.5px] text-muted">{pr.sub}</span>
                    </button>
                  );
                })}
              </div>
            </div>

            <div className="space-y-1.5">
              <span className="block text-xs font-medium text-secondary">Frame Rate</span>
              <Select value={fps} onValueChange={setFps}>
                <SelectTrigger aria-label="Frame Rate">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="24">24 fps (Sinematik)</SelectItem>
                  <SelectItem value="25">25 fps (PAL)</SelectItem>
                  <SelectItem value="30">30 fps (Standar TikTok / Reels / Shopee)</SelectItem>
                  <SelectItem value="60">60 fps (Gerak cepat)</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <div className="flex items-center justify-between rounded-md border border-border bg-[#0F131B] px-3 py-2.5">
              <div className="space-y-0.5">
                <div className="text-xs font-medium text-foreground">Pangkas jeda senyap otomatis</div>
                <div className="text-[11px] text-muted">Rapikan hening di awal dan akhir rekaman</div>
              </div>
              <Switch
                checked={trimSilence}
                onCheckedChange={setTrimSilence}
                aria-label="Pangkas jeda senyap otomatis"
              />
            </div>

            <Button type="submit" className="w-full" disabled={submitting}>
              {submitting ? 'Membuat Proyek…' : 'Buat & Masuk Studio'}
            </Button>

            <p className="text-[11px] text-muted text-center">
              Resolusi dan FPS dikunci setelah proyek dibuat agar semua klip dinormalisasi seragam.
            </p>
          </form>
        </section>
      </div>
    </div>
  );
}
