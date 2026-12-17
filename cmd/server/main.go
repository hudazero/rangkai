// Command server menjalankan aplikasi Rangkai: API, worker render, dan UI web.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"rangkai/internal/agent"
	"rangkai/internal/ai"
	"rangkai/internal/api"
	"rangkai/internal/config"
	"rangkai/internal/media"
	"rangkai/internal/score"
	"rangkai/internal/storage"
	"rangkai/internal/store"
	"rangkai/internal/worker"
	"rangkai/web"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("server berhenti karena error", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	// Ctrl+C (atau SIGTERM dari Docker nanti) mematikan server dengan rapi.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.AI.Enabled() {
		log.Info("AI aktif", "ai", cfg.AI)
	} else {
		log.Info("AI nonaktif: RANGKAI_AI_BASE_URL kosong")
	}

	tools, err := media.FindTools(ctx, cfg.FFmpegPath, cfg.FFprobePath)
	if err != nil {
		return err
	}
	log.Info("ffmpeg ditemukan", "path", tools.FFmpeg, "versi", tools.Version)

	layout := storage.Layout{Root: cfg.DataDir}
	st, err := store.Open(ctx, layout.DB())
	if err != nil {
		return err
	}
	defer st.Close()

	// Pekerjaan yang terpotong karena server mati sebelumnya dikembalikan ke
	// antrian; upload yang belum selesai dibuang.
	broken, err := st.RecoverInterrupted(ctx)
	if err != nil {
		return err
	}
	for _, c := range broken {
		if err := os.Remove(layout.Upload(c.ProjectID, c.ID, c.OriginalName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Warn("gagal menghapus upload yang terputus", "klip", c.ID, "err", err)
		}
	}
	if len(broken) > 0 {
		log.Info("upload yang terputus dibuang", "jumlah", len(broken))
	}

	// Folder proyek yang sudah dihapus tetapi tertinggal di disk (misalnya
	// karena file masih dibuka saat dihapus) dibersihkan sebelum worker dan
	// server berjalan.
	if n, err := layout.RemoveOrphanProjects(func(id int64) (bool, error) {
		return st.ProjectDeleted(ctx, id)
	}); err != nil {
		log.Warn("gagal membersihkan folder proyek yang sudah dihapus", "terhapus", n, "err", err)
	} else if n > 0 {
		log.Info("folder proyek yang sudah dihapus dibuang", "jumlah", n)
	}

	// Sisa file sementara yang terpotong (.tmp, daftar concat) dari
	// normalisasi dan render, serta cache pratinjau versi lama, dibuang
	// sebelum worker berjalan.
	if n, err := layout.RemoveTemps(); err != nil {
		log.Warn("gagal membersihkan file sementara", "terhapus", n, "err", err)
	} else if n > 0 {
		log.Info("file sementara dibuang", "jumlah", n)
	}

	// Klip yang dinormalisasi oleh versi pipeline lama diproses ulang, begitu
	// juga output yang memakainya.
	clips, outputs, err := st.RequeueStaleClips(ctx, media.NormVersion)
	if err != nil {
		return err
	}
	if clips > 0 {
		log.Info("klip versi lama diproses ulang", "klip", clips, "output", outputs, "versi", media.NormVersion)
	}

	// Transkrip yang terpotong dilanjutkan bila STT aktif. Klip siap yang
	// belum punya transkrip (misalnya diupload saat STT belum diisi) ikut
	// diantrikan.
	aiClient := ai.New(cfg.AI, nil)
	if aiClient != nil {
		aiClient.SetFFmpegPath(tools.FFmpeg)
		aiClient.SetLogger(log)
	}
	if err := st.RecoverTranscripts(ctx, aiClient.STTEnabled()); err != nil {
		return err
	}
	// Giliran asisten AI yang terpotong ditutup; usulan yang sedang
	// dijalankan ditandai tidak pasti. Usulan yang masih menunggu jawaban
	// dibiarkan supaya tetap bisa dijawab.
	if err := agent.Recover(ctx, st, log); err != nil {
		return err
	}
	var stt worker.Transcriber // tetap nil bila STT tidak aktif, bukan *ai.Client nil
	if aiClient.STTEnabled() {
		stt = aiClient
		n, err := st.QueueStartedTranscripts(ctx)
		if err != nil {
			return err
		}
		if n > 0 {
			log.Info("klip diantrikan untuk transkrip", "jumlah", n)
		}
	}

	var scorer worker.PairScorer // tetap nil bila tidak aktif, bukan *ai.Client nil
	var draftRanker score.DraftRanker
	scoreVersion, rankVersion := "", ""
	if aiClient.LLMEnabled() {
		scorer = aiClient
		draftRanker = aiClient
		scoreVersion = aiClient.ScoreVersion()
		rankVersion = aiClient.RankVersion()
		// Pasangan yang gagal dinilai saat server sebelumnya dicoba lagi.
		n, err := st.ClearFailedPairScores(ctx, 0)
		if err != nil {
			return err
		}
		if n > 0 {
			log.Info("penilaian AI yang gagal akan dicoba lagi", "pasangan", n)
		}
		// Begitu juga urutan lanjutan yang gagal.
		n, err = st.ClearFailedSlotRanks(ctx, 0)
		if err != nil {
			return err
		}
		if n > 0 {
			log.Info("urutan lanjutan AI yang gagal akan dicoba lagi", "slot", n)
		}
		if !aiClient.STTEnabled() {
			log.Info("penilaian visual aktif tanpa transkrip otomatis")
		}
	}

	if existingProjects, err := st.ListProjects(ctx); err == nil {
		for _, p := range existingProjects {
			_ = st.SetDuplicates(ctx, p.ID, nil)
		}
	}

	w := worker.New(st, tools, layout, log, worker.Options{
		Workers:       cfg.Workers,
		STTWorkers:    cfg.AI.STTConcurrency,
		VisionWorkers: cfg.AI.VisionConcurrency,
		ManualAIStart: true,
		MinFreeBytes:  cfg.MinFreeBytes,
		STT:           stt,
		Scorer:        scorer,
	})
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		w.Run(ctx)
	}()

	// Render dari tombol dan dari asisten memakai layanan yang sama (satu
	// mutex per proyek).
	rs := &api.RenderService{
		Store:        st,
		Layout:       layout,
		Worker:       w,
		STTEnabled:   aiClient.STTEnabled(),
		ScoreVersion: scoreVersion,
		RankVersion:  rankVersion,
		Log:          log,
	}
	// Asisten AI butuh model chat. runner tetap nil sungguhan bila mati,
	// dan AI tidak pernah diisi *ai.Client nil.
	var runner *agent.Runner
	if aiClient.LLMEnabled() {
		runner = agent.New(agent.Deps{
			Store:        st,
			AI:           aiClient,
			Edges:        tools,
			Frames:       tools,
			Layout:       layout,
			Queue:        w,
			Renderer:     rs,
			DraftRanker:  draftRanker,
			Tools:        tools,
			ScoreVersion: scoreVersion,
			RankVersion:  rankVersion,
			STTEnabled:   aiClient.STTEnabled(),
			Log:          log.With("komponen", "asisten"),
		})
		log.Info("asisten AI aktif")
	} else {
		log.Info("asisten AI nonaktif: butuh RANGKAI_AI_BASE_URL dan RANGKAI_LLM_MODEL")
	}

	srv := &http.Server{
		Addr: cfg.Addr,
		Handler: api.NewHandler(api.Deps{
			Store:          st,
			Tools:          tools,
			Layout:         layout,
			Worker:         w,
			Log:            log,
			MaxUploadBytes: cfg.MaxUploadBytes,
			MinFreeBytes:   cfg.MinFreeBytes,
			STTEnabled:     aiClient.STTEnabled(),
			LLMEnabled:     aiClient.LLMEnabled(),
			ScoreVersion:   scoreVersion,
			RankVersion:    rankVersion,
			DraftRanker:    draftRanker,
			LLMConcurrency: cfg.AI.LLMConcurrency,
			ComposeTimeout: cfg.ComposeTimeout,
			Static:         web.Static(),
			AllowedHosts:   cfg.AllowedHosts,
			Agent:          runner,
			Render:         rs,
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}

	if runner != nil {
		// srv.Shutdown menghentikan semua giliran dan menutup stream SSE
		// (koneksi yang masih terbuka tidak ditunggu sampai batas waktu).
		srv.RegisterOnShutdown(runner.Shutdown)
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("server berjalan", "url", "http://"+cfg.Addr, "data", cfg.DataDir, "worker", cfg.Workers,
			"min_free_mb", cfg.MinFreeBytes>>20)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err = <-errCh:
		stop()
	case <-ctx.Done():
	}

	log.Info("mematikan server...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if serr := srv.Shutdown(shutdownCtx); serr != nil && err == nil {
		err = serr
	}
	if runner != nil {
		// Giliran asisten menulis status akhirnya ke database; tunggu sebelum
		// worker selesai dan database ditutup.
		waitCtx, cancelWait := context.WithTimeout(context.Background(), 10*time.Second)
		if werr := runner.Wait(waitCtx); werr != nil {
			log.Warn("giliran asisten belum selesai saat server berhenti", "err", werr)
		}
		cancelWait()
	}
	// Worker berhenti karena ctx sudah dibatalkan; pekerjaan yang sedang
	// berjalan dikembalikan ke antrian sebelum database ditutup.
	<-workerDone
	return err
}
