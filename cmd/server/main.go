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

	"rangkai/internal/ai"
	"rangkai/internal/api"
	"rangkai/internal/config"
	"rangkai/internal/dedup"
	"rangkai/internal/media"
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
	if err := st.RecoverTranscripts(ctx, aiClient.STTEnabled()); err != nil {
		return err
	}
	var stt worker.Transcriber // tetap nil bila STT tidak aktif, bukan *ai.Client nil
	if aiClient.STTEnabled() {
		stt = aiClient
		n, err := st.QueueTranscripts(ctx)
		if err != nil {
			return err
		}
		if n > 0 {
			log.Info("klip diantrikan untuk transkrip", "jumlah", n)
		}
	}

	// Penilaian AI membaca transkrip, jadi butuh LLM dan STT sekaligus.
	var scorer worker.PairScorer // tetap nil bila tidak aktif, bukan *ai.Client nil
	scoreVersion := ""
	switch {
	case aiClient.LLMEnabled() && aiClient.STTEnabled():
		scorer = aiClient
		scoreVersion = aiClient.ScoreVersion()
		// Pasangan yang gagal dinilai saat server sebelumnya dicoba lagi.
		n, err := st.ClearFailedPairScores(ctx, 0)
		if err != nil {
			return err
		}
		if n > 0 {
			log.Info("penilaian AI yang gagal akan dicoba lagi", "pasangan", n)
		}
	case aiClient.LLMEnabled():
		log.Info("penilaian AI nonaktif: butuh RANGKAI_STT_MODEL juga")
	}

	checker := dedup.New(st, log)
	w := worker.New(st, tools, layout, log, worker.Options{
		Workers:      cfg.Workers,
		MinFreeBytes: cfg.MinFreeBytes,
		Dedup:        checker,
		STT:          stt,
		Scorer:       scorer,
	})
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		w.Run(ctx)
	}()

	srv := &http.Server{
		Addr: cfg.Addr,
		Handler: api.NewHandler(api.Deps{
			Store:          st,
			Tools:          tools,
			Layout:         layout,
			Worker:         w,
			Dedup:          checker,
			Log:            log,
			MaxUploadBytes: cfg.MaxUploadBytes,
			MinFreeBytes:   cfg.MinFreeBytes,
			STTEnabled:     aiClient.STTEnabled(),
			LLMEnabled:     aiClient.LLMEnabled(),
			ScoreVersion:   scoreVersion,
			Static:         web.Static(),
		}),
		ReadHeaderTimeout: 10 * time.Second,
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
	// Worker berhenti karena ctx sudah dibatalkan; pekerjaan yang sedang
	// berjalan dikembalikan ke antrian sebelum database ditutup.
	<-workerDone
	return err
}
