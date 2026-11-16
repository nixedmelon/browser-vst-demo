package main

import (
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func main() {
	addr := flag.String("addr", "http://localhost:8080", "gateway address")
	timeout := flag.Duration("timeout", 30*time.Second, "total timeout")
	instrument := flag.String("instrument", "surge-xt", "catalog key for the instrument node")
	effect := flag.String("effect", "surge-xt-effects", "catalog key for the effect node")
	chain := flag.Bool("chain", false, "route the instrument through an effect node")
	killNode := flag.Bool("kill", false, "stop the instrument container after it becomes ready")
	jpegOut := flag.String("jpeg-out", "", "write the latest editor JPEG frame to this path")
	effectJpegOut := flag.String("effect-jpeg-out", "", "write the latest chain effect editor JPEG frame to this path")
	jpegDir := flag.String("jpeg-dir", "", "write every editor JPEG frame to this directory")
	effectEditor := flag.Bool("effect-editor", false, "open the editor of the chain effect node")
	earlyEditor := flag.Bool("early-editor", false, "open the editor before the nodes become ready")
	noEditor := flag.Bool("no-editor", false, "do not open the instrument editor")
	hold := flag.Duration("hold", 0, "keep streaming for this long after the first complete result")
	pressHold := flag.Duration("press-hold", 0, "keep the mouse button held for this long at each click point")
	postReady := flag.Duration("post-ready-timeout", 20*time.Second, "time allowed after the nodes become ready")
	clickDelay := flag.Duration("click-delay", 2*time.Second, "wait after the note and editor open before clicking")
	clickX := flag.Int("click-x", -1, "drag at this editor x after the editor opens")
	clickY := flag.Int("click-y", -1, "drag at this editor y after the editor opens")
	clickPoints := flag.String("click-points", "", "semicolon-separated x:y editor points to click after the editor opens")
	hoverX := flag.Int("hover-x", -1, "move the editor pointer to this x after clicking")
	hoverY := flag.Int("hover-y", -1, "move the editor pointer to this y after clicking")
	dragY := flag.Int("drag-y", -30, "vertical drag distance for each click point")
	dragX := flag.Int("drag-x", 0, "horizontal drag distance for each click point")
	reopen := flag.Bool("reopen", false, "close and reopen the editor after the click to force a fresh frame")
	flag.Parse()

	type clickPoint struct{ x, y int }
	var points []clickPoint
	if *clickPoints != "" {
		for _, entry := range strings.Split(*clickPoints, ";") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			var point clickPoint
			if _, err := fmt.Sscanf(entry, "%d:%d", &point.x, &point.y); err != nil {
				log.Fatalf("bad -click-points entry %q: %v", entry, err)
			}
			points = append(points, point)
		}
	}
	if *clickX >= 0 && *clickY >= 0 {
		points = append(points, clickPoint{*clickX, *clickY})
	}

	response, err := http.Post(*addr+"/api/sessions", "application/json", nil)
	if err != nil {
		log.Fatal(err)
	}
	defer response.Body.Close()

	var session struct {
		ID    string `json:"id"`
		Token string `json:"token"`
		WS    string `json:"ws"`
	}
	if err := json.NewDecoder(response.Body).Decode(&session); err != nil {
		log.Fatal(err)
	}
	fmt.Println("session:", session.ID)

	socketURL := "ws" + strings.TrimPrefix(*addr, "http") + session.WS
	if session.Token != "" {
		socketURL += "?token=" + session.Token
	}
	socket, _, err := websocket.DefaultDialer.Dial(socketURL, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer socket.Close()

	if err := socket.WriteJSON(map[string]any{"op": "start"}); err != nil {
		log.Fatal(err)
	}
	if err := socket.WriteJSON(map[string]any{"op": "add_node", "id": "n1", "plugin": *instrument}); err != nil {
		log.Fatal(err)
	}
	if *chain {
		if err := socket.WriteJSON(map[string]any{"op": "add_node", "id": "n2", "plugin": *effect}); err != nil {
			log.Fatal(err)
		}
	}
	if *earlyEditor && !*noEditor {
		if err := socket.WriteJSON(map[string]any{"op": "editor", "node": "n1", "open": true}); err != nil {
			log.Fatal(err)
		}
		if *chain && *effectEditor {
			if err := socket.WriteJSON(map[string]any{"op": "editor", "node": "n2", "open": true}); err != nil {
				log.Fatal(err)
			}
		}
	}

	deadline := time.Now().Add(*timeout)
	ready := map[string]bool{}
	noted := false
	killed := false
	offline := false
	pcmFrames := 0
	pcmAfterKill := 0
	jpegFrames := 0
	effectJpegFrames := 0
	var pcmPeak int16
	var notedAt time.Time
	var editorAt time.Time
	var lastPcmAt time.Time
	var pcmMaxGap time.Duration
	pcmGaps := 0

	var completedAt time.Time
	clicked := false

	for time.Now().Before(deadline) {
		messageType, payload, err := socket.ReadMessage()
		if err != nil {
			log.Fatal(err)
		}
		if (len(points) > 0 || (*hoverX >= 0 && *hoverY >= 0)) && !clicked && !editorAt.IsZero() && time.Since(editorAt) > *clickDelay {
			clicked = true
			pointer := func(kind string, x, y int) {
				_ = socket.WriteJSON(map[string]any{
					"op": "pointer", "node": "n1", "x": x, "y": y, "button": 0, "kind": kind,
				})
			}
			if len(points) > 0 {
				pointer("move", 5, 5)
				pointer("down", 5, 5)
				pointer("up", 5, 5)
				time.Sleep(300 * time.Millisecond)
				for index, point := range points {
					pointer("move", point.x, point.y)
					pointer("down", point.x, point.y)
					pointer("move", point.x+*dragX, point.y+*dragY)
					if *pressHold > 0 && index == len(points)-1 {
						time.Sleep(*pressHold)
					}
					pointer("up", point.x+*dragX, point.y+*dragY)
					time.Sleep(400 * time.Millisecond)
				}
			}
			if *hoverX >= 0 && *hoverY >= 0 {
				pointer("move", *hoverX, *hoverY)
				time.Sleep(300 * time.Millisecond)
				pointer("move", *hoverX+2, *hoverY)
				time.Sleep(300 * time.Millisecond)
				pointer("move", *hoverX, *hoverY)
			}
			if *reopen && len(points) > 0 {
				time.Sleep(500 * time.Millisecond)
				_ = socket.WriteJSON(map[string]any{"op": "editor", "node": "n1", "open": false})
				time.Sleep(500 * time.Millisecond)
				_ = socket.WriteJSON(map[string]any{"op": "editor", "node": "n1", "open": true})
			}
		}
		if messageType == websocket.TextMessage {
			var message struct {
				Op         string            `json:"op"`
				ID         string            `json:"id"`
				Node       string            `json:"node"`
				Status     string            `json:"status"`
				Error      string            `json:"error"`
				Parameters []json.RawMessage `json:"parameters"`
			}
			if json.Unmarshal(payload, &message) == nil && message.Op == "node" {
				fmt.Printf("node %s status=%s error=%s\n", message.ID, message.Status, message.Error)
			}
			if json.Unmarshal(payload, &message) == nil && message.Op == "parameters" {
				fmt.Printf("parameters %s=%d\n", message.Node, len(message.Parameters))
			}
			if json.Unmarshal(payload, &message) == nil && message.Op == "node" && message.ID == "n1" && message.Status == "offline" {
				offline = true
			}
			if json.Unmarshal(payload, &message) == nil && message.Op == "node" && message.Status == "ready" {
				ready[message.ID] = true
				allReady := ready["n1"] && (!*chain || ready["n2"])
				if allReady && !noted {
					noted = true
					notedAt = time.Now()
					fmt.Println("all nodes ready; sending note and editor")
					if *chain {
						if err := socket.WriteJSON(map[string]any{"op": "connect", "from": "n1", "to": "n2"}); err != nil {
							log.Fatal(err)
						}
					}
					if err := socket.WriteJSON(map[string]any{"op": "note_on", "node": "n1", "key": 60, "velocity": 0.8}); err != nil {
						log.Fatal(err)
					}
					if !*earlyEditor && !*noEditor {
						if err := socket.WriteJSON(map[string]any{"op": "editor", "node": "n1", "open": true}); err != nil {
							log.Fatal(err)
						}
						if *chain && *effectEditor {
							if err := socket.WriteJSON(map[string]any{"op": "editor", "node": "n2", "open": true}); err != nil {
								log.Fatal(err)
							}
						}
					}
					deadline = time.Now().Add(*postReady)
				}
			}
			continue
		}
		if len(payload) < 2 {
			continue
		}
		if *killNode && noted && !killed && time.Since(notedAt) > time.Second {
			killed = true
			go func() {
				_ = exec.Command("podman", "stop", "vst-demo-"+session.ID+"-n1").Run()
			}()
		}
		switch payload[0] {
		case 1:
			pcmFrames++
			now := time.Now()
			if !lastPcmAt.IsZero() {
				gap := now.Sub(lastPcmAt)
				if gap > pcmMaxGap {
					pcmMaxGap = gap
				}
				if gap > 25*time.Millisecond {
					pcmGaps++
				}
			}
			lastPcmAt = now
			if killed {
				pcmAfterKill++
			}
			if noted {
				for index := 1; index+1 < len(payload); index += 2 {
					sample := int16(binary.LittleEndian.Uint16(payload[index : index+2]))
					if sample > pcmPeak {
						pcmPeak = sample
					}
					if -sample > pcmPeak {
						pcmPeak = -sample
					}
				}
			}
		case 2:
			if len(payload) < 2 {
				continue
			}
			idLength := int(payload[1])
			offset := 2 + idLength + 8
			if offset > len(payload) {
				continue
			}
			nodeID := string(payload[2 : 2+idLength])
			if nodeID == "n2" {
				effectJpegFrames++
				if *effectJpegOut != "" {
					_ = os.WriteFile(*effectJpegOut, payload[offset:], 0o644)
				}
				continue
			}
			jpegFrames++
			if editorAt.IsZero() {
				editorAt = time.Now()
			}
			if *jpegOut != "" {
				_ = os.WriteFile(*jpegOut, payload[offset:], 0o644)
			}
			if *jpegDir != "" {
				path := fmt.Sprintf("%s/frame-%05d.jpg", *jpegDir, jpegFrames)
				_ = os.WriteFile(path, payload[offset:], 0o644)
			}
		}
		complete := ready["n1"] && (!*chain || ready["n2"]) && pcmFrames > 50 && (*noEditor || jpegFrames > 0) && pcmPeak > 100 &&
			(!*effectEditor || effectJpegFrames > 0)
		if complete && (!*killNode || offline) {
			if *hold <= 0 {
				break
			}
			if completedAt.IsZero() {
				completedAt = time.Now()
			}
			if time.Since(completedAt) >= *hold {
				break
			}
		}
	}

	fmt.Printf("n1=%t n2=%t offline=%t pcmFrames=%d pcmGaps=%d pcmMaxGap=%s pcmAfterKill=%d jpegFrames=%d effectJpegFrames=%d pcmPeak=%d\n",
		ready["n1"], ready["n2"], offline, pcmFrames, pcmGaps, pcmMaxGap.Round(time.Millisecond), pcmAfterKill, jpegFrames, effectJpegFrames, pcmPeak)
	_ = socket.WriteJSON(map[string]any{"op": "quit"})
	time.Sleep(200 * time.Millisecond)

	deleteURL := *addr + "/api/sessions/" + session.ID
	if session.Token != "" {
		deleteURL += "?token=" + session.Token
	}
	request, err := http.NewRequest(http.MethodDelete, deleteURL, nil)
	if err == nil {
		if deleteResponse, deleteErr := http.DefaultClient.Do(request); deleteErr == nil {
			deleteResponse.Body.Close()
		}
	}

	success := ready["n1"] && (!*chain || ready["n2"]) && pcmFrames > 0 && (*noEditor || jpegFrames > 0) && pcmPeak > 100 &&
		(!*effectEditor || effectJpegFrames > 0)
	if *killNode {
		success = success && offline
	}
	if !success {
		os.Exit(1)
	}
}
