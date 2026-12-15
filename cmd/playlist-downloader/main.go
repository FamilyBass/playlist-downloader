// Family Downloader : téléchargement de playlists YouTube / SoundCloud en WAV,
// authentification déléguée à Family Planning.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"playlist-downloader/frontend"
	"playlist-downloader/internal/audit"
	"playlist-downloader/internal/auth"
	"playlist-downloader/internal/config"
	"playlist-downloader/internal/downloader"
	"playlist-downloader/internal/handlers"
	"playlist-downloader/internal/jobs"
)

// version est fixée à la compilation (-ldflags "-X main.version=v1.2.3").
var version = "dev"

func main() {
	envFile := os.Getenv("FAMILY_DL_ENV_FILE")
	if envFile == "" {
		envFile = ".env"
	}
	if err := config.LoadDotEnv(envFile); err != nil {
		log.Fatalf("lecture de %s : %v", envFile, err)
	}
	showVersion := flag.Bool("version", false, "affiche la version et quitte")
	addr := flag.String("addr", "", "adresse d'écoute (remplace FAMILY_DL_ADDR)")
	flag.Parse()
	if *showVersion {
		os.Stdout.WriteString(version + "\n")
		return
	}
	if *addr != "" {
		os.Setenv("FAMILY_DL_ADDR", *addr)
	}
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	for _, d := range []string{cfg.WorkDir, cfg.DataDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			log.Fatalf("dossier %s : %v", d, err)
		}
	}
	if err := jobs.PurgeWorkDir(cfg.WorkDir); err != nil {
		log.Fatalf("purge du dossier de travail : %v", err)
	}

	var authn auth.Authenticator
	if cfg.DevUser != "" {
		dev, err := auth.ParseDevUser(cfg.DevUser)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("ATTENTION : authentification factice (%s, rôle %s), réservée au développement local", dev.U.Pseudo, dev.U.Role)
		authn = dev
	} else {
		authn = auth.NewPlanning(cfg.PlanningURL, cfg.SessionCookie, cfg.AuthCacheTTL)
	}

	tool := &downloader.Exec{
		YtDlp:      cfg.YtDlpPath,
		Ffmpeg:     cfg.FfmpegPath,
		Cookies:    cfg.YtDlpCookies,
		JSRuntimes: cfg.YtDlpJSRuntimes,
		CacheDir:   filepath.Join(cfg.DataDir, "yt-dlp-cache"),
	}

	auditLog := audit.New(filepath.Join(cfg.DataDir, "audit"), cfg.AuditRetention)
	mgr := jobs.New(jobs.Config{
		WorkDir:          cfg.WorkDir,
		MaxTracks:        cfg.MaxTracks,
		MaxTrackDuration: cfg.MaxTrackDuration,
		MaxJobBytes:      cfg.MaxJobBytes,
		MinFreeBytes:     cfg.MinFreeBytes,
		MaxQueued:        cfg.MaxQueued,
		TTL:              cfg.JobTTL,
		AbandonAfter:     cfg.AbandonAfter,
	}, tool, func(uid int64, host string, n int) {
		if err := auditLog.Record(uid, host, n); err != nil {
			log.Printf("journal d'audit : %v", err)
		}
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Versions des outils : vérifiées au démarrage puis toutes les heures
	// (yt-dlp est mis à jour par un timer, sans redémarrer le service).
	var tools atomic.Value
	checkTools := func() {
		t := handlers.Tools{
			YtDlp:  downloader.Version(ctx, cfg.YtDlpPath, "--version"),
			Ffmpeg: downloader.Version(ctx, cfg.FfmpegPath, "-version"),
		}
		if t.YtDlp == "" {
			log.Printf("ATTENTION : yt-dlp introuvable (%s)", cfg.YtDlpPath)
		}
		if t.Ffmpeg == "" {
			log.Printf("ATTENTION : ffmpeg introuvable (%s)", cfg.FfmpegPath)
		}
		tools.Store(t)
	}
	checkTools()
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				checkTools()
				_ = auditLog.Purge()
			}
		}
	}()
	_ = auditLog.Purge()

	go mgr.Run(ctx)
	go mgr.Janitor(ctx, time.Minute)

	srv := &http.Server{
		Addr: cfg.Addr,
		Handler: handlers.New(handlers.Options{
			Jobs:          mgr,
			Guard:         auth.NewGuard(authn, cfg.AllowedRoles),
			AllowedOrigin: cfg.AllowedOrigin,
			LoginURL:      cfg.PlanningLoginURL,
			Version:       version,
			WorkDir:       cfg.WorkDir,
			MaxTracks:     cfg.MaxTracks,
			MaxTrackMin:   int(cfg.MaxTrackDuration.Minutes()),
			JobTTLMin:     int(cfg.JobTTL.Minutes()),
			AbandonMin:    int(cfg.AbandonAfter.Minutes()),
			Tools:         func() handlers.Tools { return tools.Load().(handlers.Tools) },
			Static:        frontend.Dist(),
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute, // prolongé par les flux SSE et les téléchargements
		IdleTimeout:       120 * time.Second,
		// Les requêtes (dont les flux SSE) sont annulées à l'arrêt du service.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	go func() {
		log.Printf("Family Downloader %s écoute sur %s (travail : %s, Family Planning : %s)", version, cfg.Addr, cfg.WorkDir, cfg.PlanningURL)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	log.Println("arrêt : annulation des tâches en cours")
	mgr.Close()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
}
