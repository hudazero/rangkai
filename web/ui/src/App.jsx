import React, { useCallback, useEffect, useState } from 'react';
import { Toaster, toast } from 'sonner';
import { api } from '@/lib/api';
import { AppSidebar } from '@/components/AppSidebar';
import { ProjectsPage } from '@/pages/ProjectsPage';
import { ProjectWorkspace } from '@/pages/project/ProjectWorkspace';

function parseHash(rawHash) {
  const clean = (rawHash || '#/').replace(/^#/, '') || '/';
  const qIdx = clean.indexOf('?');
  const path = qIdx >= 0 ? clean.slice(0, qIdx) : clean;
  const params = new URLSearchParams(qIdx >= 0 ? clean.slice(qIdx + 1) : '');

  const projMatch = path.match(/^\/p\/(\d+)$/);
  if (projMatch) {
    const rawTab = params.get('tab');
    const validTab = rawTab === 'clips' || rawTab === 'matrix' || rawTab === 'outputs' ? rawTab : '';
    return {
      page: 'project',
      projectId: Number(projMatch[1]),
      tab: validTab || 'matrix',
      explicitTab: Boolean(validTab),
    };
  }

  return {
    page: 'home',
    focusNew: path === '/new',
  };
}

export function App() {
  const [route, setRoute] = useState(() => parseHash(window.location.hash));
  const [projects, setProjects] = useState([]);
  const [loadingGlobal, setLoadingGlobal] = useState(true);
  const [activeProject, setActiveProject] = useState(null);
  const [studioCounts, setStudioCounts] = useState({ clips: 0, drafts: 0, outputs: 0 });

  const loadGlobal = useCallback(async () => {
    try {
      const projRes = await api('GET', '/api/projects');
      setProjects(projRes?.projects || []);
    } catch {
    } finally {
      setLoadingGlobal(false);
    }
  }, []);

  useEffect(() => {
    loadGlobal();
  }, [loadGlobal]);

  useEffect(() => {
    const onHash = () => setRoute(parseHash(window.location.hash));
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  }, []);

  const navigate = useCallback((nextHash, replace = false) => {
    if (replace) {
      window.history.replaceState(null, '', nextHash);
      setRoute(parseHash(nextHash));
    } else if (window.location.hash === nextHash) {
      setRoute(parseHash(nextHash));
    } else {
      window.location.hash = nextHash;
    }
  }, []);

  const handleProjectLoaded = useCallback((proj, counts) => {
    setActiveProject(proj);
    setStudioCounts(counts);
  }, []);

  async function handleDeleteActiveProject() {
    if (!activeProject) return;
    if (!window.confirm(`Hapus proyek "${activeProject.name}" beserta semua klip dan videonya?`)) return;
    try {
      await api('DELETE', `/api/projects/${activeProject.id}`);
      toast.success('Proyek dihapus.');
      setActiveProject(null);
      await loadGlobal();
      navigate('#/');
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <div className="min-h-screen flex flex-col lg:flex-row bg-background text-foreground">
      <AppSidebar
        route={route}
        projects={projects}
        activeProject={route.page === 'project' ? (activeProject?.id === route.projectId ? activeProject : { id: route.projectId, name: `Proyek #${route.projectId}`, width: 1080, height: 1920, fps: 30 }) : null}
        studioCounts={studioCounts}
        onNavigate={navigate}
        onDeleteProject={route.page === 'project' ? handleDeleteActiveProject : null}
      />

      <main className="flex-1 flex flex-col min-w-0">
        {route.page === 'home' && (
          <ProjectsPage
            projects={projects}
            loading={loadingGlobal}
            focusNew={route.focusNew}
            onNavigate={navigate}
            onReloadGlobal={loadGlobal}
          />
        )}

        {route.page === 'project' && (
          <ProjectWorkspace
            projectId={route.projectId}
            activeTab={route.tab}
            explicitTab={route.explicitTab}
            onProjectLoaded={handleProjectLoaded}
            onNavigate={navigate}
          />
        )}
      </main>

      <Toaster
        theme="dark"
        position="bottom-right"
        toastOptions={{
          style: {
            background: '#181D27',
            border: '1px solid #323A4B',
            color: '#F3F5F8',
            fontSize: '13px',
          },
        }}
      />
    </div>
  );
}
