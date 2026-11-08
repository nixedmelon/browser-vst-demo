package main

import (
	"flag"
	"log"

	"vst-browser-demo/internal/engine"
)

func main() {
	id := flag.String("id", "", "session id")
	sock := flag.String("sock", "", "engine unix socket")
	flag.Parse()

	if *id == "" || *sock == "" {
		log.Fatal("--id and --sock are required")
	}
	if err := engine.Run(*id, *sock); err != nil {
		log.Fatal(err)
	}
}
