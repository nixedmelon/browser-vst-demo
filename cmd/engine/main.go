package main

import (
	"log"
	"os"
	"vst-browser-demo/internal/config"
	"vst-browser-demo/internal/engine"
)

func main() {
	cfg, err := config.LoadEngine(os.Args[1:], os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	if err := engine.Run(cfg); err != nil {
		log.Fatal(err)
	}
}
