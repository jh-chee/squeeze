package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/jh-chee/squeeze/internal/app"
)

func main() {
	if err := run(); err != nil {
		log.Print(err)
		waitIfOwnConsole()
		os.Exit(1)
	}
}

func run() error {
	var (
		root        = flag.String("root", "", "optional media root; omit to choose it from the UI")
		dataDir     = flag.String("data-dir", "", "directory for the persistent library database")
		addr        = flag.String("addr", "127.0.0.1:8787", "HTTP listen address")
		openBrowser = flag.Bool("open", true, "open the web interface in the default browser")
	)
	flag.Parse()

	absRoot := ""
	if *root != "" {
		var err error
		absRoot, err = filepath.Abs(*root)
		if err != nil {
			return fmt.Errorf("resolve media root: %w", err)
		}
		info, err := os.Stat(absRoot)
		if err != nil {
			return fmt.Errorf("open media root: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("media root is not a directory: %s", absRoot)
		}
	}

	server, err := app.NewWithOptions(absRoot, app.Options{DataDir: *dataDir})
	if err != nil {
		return err
	}
	defer server.Close()

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           server.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	url := browserURL(*addr)
	activeRoot := server.Root()
	if activeRoot == "" {
		fmt.Printf("Squeeze is ready at %s — choose a media folder in the browser.\n", url)
	} else {
		fmt.Printf("Squeeze is serving %s at %s\n", strings.ReplaceAll(activeRoot, "\n", ", "), url)
	}
	if *openBrowser {
		go func() {
			time.Sleep(450 * time.Millisecond)
			_ = launchBrowser(url)
		}()
	}

	signals, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	serveErr := make(chan error, 1)
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()

	select {
	case err := <-serveErr:
		return err
	case <-signals.Done():
		stopSignals()
	}

	fmt.Println("\nStopping Squeeze — cancelling running encodes and saving the queue.")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// An open video stream can hold a connection indefinitely, so fall back to
	// dropping connections rather than waiting forever for a graceful close.
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		_ = httpServer.Close()
	}
	// Close cancels in-flight encodes, records them as interrupted, and closes
	// the library database.
	return server.Close()
}

func browserURL(addr string) string {
	host := addr
	if strings.HasPrefix(host, ":") {
		host = "127.0.0.1" + host
	}
	if strings.HasPrefix(host, "0.0.0.0:") {
		host = "127.0.0.1:" + strings.TrimPrefix(host, "0.0.0.0:")
	}
	return "http://" + host
}

func launchBrowser(url string) error {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		command = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		command = exec.Command("open", url)
	default:
		command = exec.Command("xdg-open", url)
	}
	return command.Start()
}
