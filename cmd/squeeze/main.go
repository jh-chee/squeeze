package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/local/vidcompressor/internal/app"
)

func main() {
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
			log.Fatalf("resolve media root: %v", err)
		}
		info, err := os.Stat(absRoot)
		if err != nil {
			log.Fatalf("open media root: %v", err)
		}
		if !info.IsDir() {
			log.Fatalf("media root is not a directory: %s", absRoot)
		}
	}

	server, err := app.NewWithOptions(absRoot, app.Options{DataDir: *dataDir})
	if err != nil {
		log.Fatal(err)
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
		fmt.Printf("Squeeze is serving %s at %s\n", activeRoot, url)
	}
	if *openBrowser {
		go func() {
			time.Sleep(450 * time.Millisecond)
			_ = launchBrowser(url)
		}()
	}
	log.Fatal(httpServer.ListenAndServe())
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
