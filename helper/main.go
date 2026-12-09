// Command amhelper is the pure-Go (CGO_ENABLED=0) Apple Music playback and
// native FairPlay engine for mygo-music-apple-music.
//
// In --remote mode it speaks line-framed JSONL over stdin/stdout, runs the
// native amcore-hiro-go engine and amhelper purely in-process (zero loopback
// TCP listener for audio), decodes and plays FairPlay ALAC/Hi-Res/Atmos/AAC/
// HE-AAC and uploaded M4A tracks via amcore-hiro-go/player, hosts a native
// Apple ID + 2FA sign-in window, and lazily serves cached private playlist
// covers on loopback when needed by the host UI.
//
// Without --remote it preserves the legacy single-line stdin config -> HTTP
// proxy contract by delegating directly to github.com/SyngUp/amcore-hiro-go/amhelper.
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
	"strings"
	"syscall"

	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/player/audio"
)

func main() {
	log.SetOutput(os.Stderr)
	log.SetFlags(log.Ltime)
	log.SetPrefix("amhelper ")

	if isSignInWindowMode(os.Args[1:]) {
		loginURL, lang, appearance := parseSignInWindowArgs(os.Args[1:])
		os.Exit(runSignInWindow(loginURL, lang, appearance))
	}

	remote := flag.Bool("remote", false, "run JSONL stdio remote playback engine")
	flag.Parse()

	if *remote {
		os.Exit(runRemoteCLI())
	}
	os.Exit(runLegacyHTTP())
}

func isSignInWindowMode(args []string) bool {
	for _, arg := range args {
		if arg == "--signin-window" || arg == "-signin-window" {
			return true
		}
	}
	return false
}

func parseSignInWindowArgs(args []string) (loginURL, lang, appearance string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--signin-window" || arg == "-signin-window":
			continue
		case arg == "--lang" || arg == "-lang":
			if i+1 < len(args) {
				i++
				lang = args[i]
			}
		case strings.HasPrefix(arg, "--lang="):
			lang = strings.TrimPrefix(arg, "--lang=")
		case arg == "--appearance" || arg == "-appearance":
			if i+1 < len(args) {
				i++
				appearance = args[i]
			}
		case strings.HasPrefix(arg, "--appearance="):
			appearance = strings.TrimPrefix(arg, "--appearance=")
		case arg == "--data-dir" || arg == "-data-dir" || arg == "--plugin-dir" || arg == "-plugin-dir":
			// Ignore deprecated flags kept only for backward compatibility.
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(arg, "--data-dir=") || strings.HasPrefix(arg, "--plugin-dir="):
			continue
		case !strings.HasPrefix(arg, "-") && loginURL == "":
			loginURL = arg
		}
	}
	return loginURL, lang, appearance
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
