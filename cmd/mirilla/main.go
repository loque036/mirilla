// Mirilla is a small, simple viewer and recorder for home cameras.
package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // time zones, also where the system has none

	"github.com/loque036/mirilla/internal/media"
	"github.com/loque036/mirilla/internal/record"
	"github.com/loque036/mirilla/internal/ring"
	"github.com/loque036/mirilla/internal/server"
	"github.com/loque036/mirilla/internal/store"
	"github.com/loque036/mirilla/internal/version"
	"github.com/loque036/mirilla/web"
)

func main() {
	do := run
	if len(os.Args) > 1 && os.Args[1] == "forward" {
		do = forward
	}
	if err := do(); err != nil {
		slog.Error("mirilla stopped", "err", err)
		os.Exit(1)
	}
}

// forward runs on a doorbell's network and tells a Mirilla elsewhere who rang.
func forward() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) != 3 {
		return errors.New("usage: mirilla forward <address of Mirilla>:<port>")
	}
	return ring.Forward(ctx, cmp.Or(os.Getenv("MIRILLA_RINGS"), ring.Port), os.Args[2])
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dir := cmp.Or(os.Getenv("MIRILLA_DATA"), "data")
	st, err := store.Open(dir)
	if err != nil {
		return err
	}
	g := media.NewGo2rtc(cmp.Or(os.Getenv("MIRILLA_GO2RTC"), "go2rtc"), dir, st.Cameras)
	library, err := record.OpenLibrary(cmp.Or(os.Getenv("MIRILLA_RECORDINGS"), filepath.Join(dir, "recordings")))
	if err != nil {
		return err
	}
	rec := record.New(library, st)
	s := server.New(st, g, rec, web.Files)

	var wg sync.WaitGroup
	wg.Go(func() { g.Run(ctx) })
	wg.Go(func() { s.Watch(ctx) })
	wg.Go(func() { rec.Run(ctx) })
	wg.Go(func() {
		if err := ring.Listen(ctx, cmp.Or(os.Getenv("MIRILLA_RINGS"), ring.Port), s.Rang); err != nil {
			slog.Warn("doorbells won't be heard", "err", err)
		}
	})

	srv := &http.Server{
		Addr:              cmp.Or(os.Getenv("MIRILLA_LISTEN"), ":8080"),
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()

	slog.Info("mirilla is listening", "address", srv.Addr, "version", version.Number)
	if st.NeedsSetup() {
		slog.Warn("no user yet: open Mirilla and create one before others can reach it")
	}
	err = srv.ListenAndServe()
	stop()
	wg.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
