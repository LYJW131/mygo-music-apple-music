// Command amhelper is the pure-Go Apple Music playback & wrapper engine for
// mygo-music-apple-music.
//
// In --remote mode it speaks line-framed JSONL over stdin/stdout, decodes and
// plays FairPlay ALAC/Atmos, Widevine AAC-LC, and uploaded M4A tracks in-process
// via helper/internal/audio (CGO_ENABLED=0), manages either a remote wrapper or
// a local macOS Virtualization.framework amdl-vz runner, and serves a one-time
// loopback 2FA sign-in page plus cached playlist covers.
//
// Without --remote it preserves the legacy single-line stdin config -> HTTP
// proxy contract by delegating directly to github.com/AMDL-Web/amcore-go/amhelper.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/AMDL-Web/amcore-go/amhelper"
	"github.com/LYJW131/mygo-music-apple-music/helper/internal/audio"
)

func main() {
	log.SetOutput(os.Stderr)
	log.SetFlags(log.Ltime)
	log.SetPrefix("amhelper ")

	remote := flag.Bool("remote", false, "run JSONL stdio remote playback engine")
	flag.Parse()

	if *remote {
		os.Exit(runRemoteCLI())
	}
	os.Exit(runLegacyHTTP())
}

func runRemoteCLI() int {
	defer audio.RestoreDevice()

	srv, err := newRemoteServer(os.Stdout)
	if err != nil {
		log.Printf("init remote server: %v", err)
		return 1
	}
	defer srv.Close()

	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigs
		srv.Close()
	}()

	srv.Serve(os.Stdin)
	return 0
}

func runLegacyHTTP() int {
	in := bufio.NewReader(os.Stdin)
	line, err := in.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		log.Print("no config on stdin")
		return 1
	}
	var cfg amhelper.Config
	if err := json.Unmarshal(line, &cfg); err != nil {
		log.Printf("config: %v", err)
		return 1
	}
	if cfg.Apple == "" {
		cfg.Apple = os.Getenv("AMHELPER_APPLE")
	}
	srv, err := amhelper.Start(cfg)
	if err != nil {
		log.Printf("start amhelper: %v", err)
		return 1
	}
	defer srv.Close()

	hello, _ := json.Marshal(map[string]any{
		"port":   srv.Port(),
		"secret": srv.Secret(),
	})
	fmt.Printf("%s\n", hello)
	_, _ = io.Copy(io.Discard, in)
	return 0
}
