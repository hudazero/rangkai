import React, { useState } from 'react';
import {
  ArrowLeft,
  Clock,
  Download,
  Film,
  FolderKanban,
  Menu,
  Sparkles,
  Trash2,
  X,
} from 'lucide-react';
import { cn } from '@/lib/utils';

function RangkaiLogo() {
  return (
    <div className="flex items-center gap-2.5">
      <div className="flex h-7 w-7 items-center justify-center rounded-md bg-[#181D27] border border-border-strong">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" aria-hidden="true">
          <path d="M5 5L11 12L5 19" stroke="#F5A623" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M19 5L13 12L19 19" stroke="#F3F5F8" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" />
          <circle cx="12" cy="12" r="1.8" fill="#F5A623" />
        </svg>
      </div>
      <span className="text-[15px] font-bold tracking-tight text-foreground">Rangkai</span>
    </div>
  );
}

function NavItem({ active, icon: Icon, label, count, onClick }) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        'group flex w-full items-center justify-between gap-2 rounded-md px-2.5 py-2 text-[13px] font-medium transition-colors cursor-pointer text-left',
        active
          ? 'bg-[#19202D] text-foreground border border-border-strong shadow-sm'
          : 'text-secondary hover:bg-raised/70 hover:text-foreground border border-transparent',
      )}
    >
      <span className="flex items-center gap-2.5 min-w-0">
        <Icon className={cn('h-4 w-4 shrink-0', active ? 'text-amber' : 'text-muted group-hover:text-secondary')} />
        <span className="truncate">{label}</span>
      </span>
      {count != null && (
        <span className={cn('text-[11px] num shrink-0', active ? 'text-amber font-semibold' : 'text-muted')}>
          ({count})
        </span>
      )}
    </button>
  );
}

export function AppSidebar({
  route,
  projects = [],
  activeProject = null,
  studioCounts = { clips: 0, drafts: 0, outputs: 0 },
  onNavigate,
  onDeleteProject,
}) {
  const [mobileOpen, setMobileOpen] = useState(false);

  const go = (hash) => {
    setMobileOpen(false);
    onNavigate(hash);
  };

  const isStudio = route.page === 'project';
  const isHome = route.page === 'home';

  const navContent = (
    <div className="flex h-full flex-col justify-between">
      <div className="space-y-5">
        <div className="flex h-14 items-center justify-between border-b border-border px-4">
          <button type="button" onClick={() => go('#/')} className="cursor-pointer focus:outline-none">
            <RangkaiLogo />
          </button>
          <button
            type="button"
            onClick={() => setMobileOpen(false)}
            className="lg:hidden rounded p-1 text-muted hover:text-foreground"
            aria-label="Tutup menu"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {isStudio && activeProject ? (
          <div className="px-3 space-y-4">
            <div className="space-y-1.5">
              <div className="px-2 text-[10.5px] font-semibold uppercase tracking-wider text-muted">
                Proyek Aktif
              </div>
              <div className="rounded-md border border-border bg-card px-2.5 py-2">
                <div className="truncate text-xs font-semibold text-foreground" title={activeProject.name}>
                  {activeProject.name}
                </div>
                <button
                  type="button"
                  onClick={() => go('#/')}
                  className="mt-1 inline-flex items-center gap-1 text-[11px] text-muted hover:text-amber transition-colors cursor-pointer"
                >
                  <ArrowLeft className="h-3 w-3" />
                  <span>Semua Proyek</span>
                </button>
              </div>
            </div>

            <nav className="space-y-1" aria-label="Menu Studio">
              <NavItem
                active={route.tab === 'clips'}
                icon={Film}
                label="Bahan Klip"
                count={studioCounts.clips}
                onClick={() => go(`#/p/${activeProject.id}?tab=clips`)}
              />
              <NavItem
                active={route.tab === 'matrix'}
                icon={Sparkles}
                label="Matrix AI"
                count={studioCounts.drafts}
                onClick={() => go(`#/p/${activeProject.id}?tab=matrix`)}
              />
              <NavItem
                active={route.tab === 'outputs'}
                icon={Download}
                label="Hasil Render"
                count={studioCounts.outputs}
                onClick={() => go(`#/p/${activeProject.id}?tab=outputs`)}
              />
            </nav>
          </div>
        ) : (
          <div className="px-3 space-y-5">
            <div className="space-y-1">
              <div className="px-2 pb-1 text-[10.5px] font-semibold uppercase tracking-wider text-muted">
                Proyek
              </div>
              <NavItem
                active={isHome}
                icon={FolderKanban}
                label="Semua Proyek"
                count={projects.length}
                onClick={() => go('#/')}
              />
            </div>

            {projects.length > 0 && (
              <div className="border-t border-border pt-4 space-y-1">
                <div className="px-2 pb-1 text-[10.5px] font-semibold uppercase tracking-wider text-muted">
                  Terakhir Dibuka
                </div>
                {projects.slice(0, 5).map((p) => (
                  <button
                    key={p.id}
                    type="button"
                    onClick={() => go(`#/p/${p.id}`)}
                    className="flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-xs text-secondary hover:bg-raised/70 hover:text-foreground transition-colors cursor-pointer text-left"
                  >
                    <Clock className="h-3.5 w-3.5 shrink-0 text-muted" />
                    <span className="truncate">{p.name}</span>
                  </button>
                ))}
              </div>
            )}
          </div>
        )}
      </div>

      <div className="border-t border-border px-4 py-3">
        {isStudio && activeProject ? (
          <div className="flex items-center justify-between gap-2">
            <span className="text-[11.5px] text-muted num">
              {activeProject.width}×{activeProject.height} · {activeProject.fps} fps
            </span>
            {onDeleteProject && (
              <button
                type="button"
                onClick={onDeleteProject}
                title="Hapus proyek ini"
                aria-label="Hapus proyek"
                className="rounded p-1 text-muted hover:bg-red-500/15 hover:text-red-300 transition-colors cursor-pointer"
              >
                <Trash2 className="h-3.5 w-3.5" />
              </button>
            )}
          </div>
        ) : (
          <div className="text-[11px] text-muted">Studio Jahit Video AI</div>
        )}
      </div>
    </div>
  );

  return (
    <>
      <div className="flex lg:hidden h-12 items-center justify-between border-b border-border bg-sidebar px-4 sticky top-0 z-30">
        <button type="button" onClick={() => go('#/')} className="cursor-pointer">
          <RangkaiLogo />
        </button>
        <button
          type="button"
          onClick={() => setMobileOpen(true)}
          className="inline-flex items-center gap-1.5 rounded-md border border-border px-2.5 py-1.5 text-xs text-foreground"
          aria-label="Buka menu navigasi"
        >
          <Menu className="h-4 w-4" />
          <span>Menu</span>
        </button>
      </div>

      {mobileOpen && (
        <div className="fixed inset-0 z-50 lg:hidden flex">
          <div className="fixed inset-0 bg-black/70" onClick={() => setMobileOpen(false)} />
          <aside className="relative z-10 w-[230px] max-w-[80vw] bg-sidebar border-r border-border h-full">
            {navContent}
          </aside>
        </div>
      )}

      <aside className="hidden lg:block w-[198px] shrink-0 border-r border-border bg-sidebar sticky top-0 h-screen">
        {navContent}
      </aside>
    </>
  );
}
