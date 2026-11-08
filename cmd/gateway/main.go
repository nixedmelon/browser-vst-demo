package main

import (
	"embed"
	"flag"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"vst-browser-demo/internal/gateway"
)

//go:embed all:dist
var dist embed.FS

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	enginePath := flag.String("engine", "./bin/engine", "engine binary")
	flag.Parse()

	if err := exec.Command("podman", "version").Run(); err != nil {
		log.Fatal("podman is required")
	}

	manager := gateway.NewManager(*enginePath)
	handler := gateway.NewServer(manager, dist)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		manager.Shutdown()
		os.Exit(0)
	}()

	log.Printf("listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, handler))
}
