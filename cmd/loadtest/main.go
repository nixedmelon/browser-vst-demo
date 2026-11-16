package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type result struct {
	create    time.Duration
	attach    time.Duration
	nodeReady time.Duration
	params    time.Duration
	err       error
}

type sessionInfo struct {
	ID    string `json:"id"`
	Token string `json:"token"`
	WS    string `json:"ws"`
}

func main() {
	addr := flag.String("addr", "http://localhost:8080", "gateway address")
	sessions := flag.Int("sessions", 1, "number of sessions")
	concurrency := flag.Int("concurrency", 1, "maximum concurrent sessions")
	plugin := flag.String("plugin", "surge-xt", "catalog key for the instrument")
	hold := flag.Duration("hold", 10*time.Second, "time to hold each session after it is ready")
	timeout := flag.Duration("timeout", 2*time.Minute, "per-session timeout")
	flag.Parse()

	if *sessions <= 0 || *concurrency <= 0 {
		log.Fatal("sessions and concurrency must be positive")
	}

	results := make(chan result, *sessions)
	sem := make(chan struct{}, *concurrency)
	var wait sync.WaitGroup
	for index := 0; index < *sessions; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results <- runSession(*addr, *plugin, *hold, *timeout)
		}()
	}
	go func() {
		wait.Wait()
		close(results)
	}()

	var collected []result
	failures := 0
	for item := range results {
		if item.err != nil {
			failures++
			fmt.Printf("failure: %v\n", item.err)
			continue
		}
		collected = append(collected, item)
	}
	report(collected)
	fmt.Printf("sessions=%d failures=%d\n", *sessions, failures)
	if failures > 0 {
		log.Fatal("load test had failures")
	}
}

func runSession(addr, plugin string, hold, timeout time.Duration) result {
	started := time.Now()
	response, err := http.Post(addr+"/api/sessions", "application/json", nil)
	if err != nil {
		return result{err: err}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return result{err: fmt.Errorf("create session: %s", response.Status)}
	}
	var session sessionInfo
	if err := json.NewDecoder(response.Body).Decode(&session); err != nil {
		return result{err: err}
	}
	created := time.Since(started)

	socketURL := "ws" + strings.TrimPrefix(addr, "http") + session.WS
	if session.Token != "" {
		socketURL += "?token=" + session.Token
	}
	socket, _, err := websocket.DefaultDialer.Dial(socketURL, nil)
	if err != nil {
		return result{err: fmt.Errorf("attach: %w", err)}
	}
	attached := time.Since(started)
	defer socket.Close()
	if err := socket.WriteJSON(map[string]any{"op": "start"}); err != nil {
		return result{err: err}
	}
	if err := socket.WriteJSON(map[string]any{"op": "add_node", "id": "n1", "plugin": plugin}); err != nil {
		return result{err: err}
	}
	_ = socket.SetReadDeadline(time.Now().Add(timeout))

	var readyAt, paramsAt time.Duration
	for readyAt == 0 || paramsAt == 0 {
		kind, payload, err := socket.ReadMessage()
		if err != nil {
			return result{err: fmt.Errorf("read: %w", err)}
		}
		if kind != websocket.TextMessage {
			continue
		}
		var message struct {
			Op         string `json:"op"`
			ID         string `json:"id"`
			Node       string `json:"node"`
			Status     string `json:"status"`
			Message    string `json:"message"`
			Parameters []any  `json:"parameters"`
		}
		if err := json.Unmarshal(payload, &message); err != nil {
			continue
		}
		switch message.Op {
		case "node":
			if message.ID == "n1" && message.Status == "ready" && readyAt == 0 {
				readyAt = time.Since(started)
			}
		case "parameters":
			if message.Node == "n1" && paramsAt == 0 {
				paramsAt = time.Since(started)
			}
		case "error":
			return result{err: fmt.Errorf("engine: %s", message.Message)}
		}
	}

	time.Sleep(hold)
	deleteURL := fmt.Sprintf("%s/api/sessions/%s?token=%s", addr, session.ID, session.Token)
	request, _ := http.NewRequest(http.MethodDelete, deleteURL, nil)
	if response, err := http.DefaultClient.Do(request); err == nil {
		response.Body.Close()
	}
	return result{create: created, attach: attached, nodeReady: readyAt, params: paramsAt}
}

func report(results []result) {
	if len(results) == 0 {
		return
	}
	type metric struct {
		name   string
		values []time.Duration
	}
	metrics := []metric{
		{"create", durations(results, func(item result) time.Duration { return item.create })},
		{"attach", durations(results, func(item result) time.Duration { return item.attach })},
		{"node_ready", durations(results, func(item result) time.Duration { return item.nodeReady })},
		{"parameters", durations(results, func(item result) time.Duration { return item.params })},
	}
	for _, item := range metrics {
		sort.Slice(item.values, func(left, right int) bool { return item.values[left] < item.values[right] })
		fmt.Printf("%s p50=%s p90=%s p99=%s max=%s\n", item.name,
			percentile(item.values, 0.50), percentile(item.values, 0.90),
			percentile(item.values, 0.99), item.values[len(item.values)-1])
	}
}

func durations(results []result, pick func(result) time.Duration) []time.Duration {
	values := make([]time.Duration, 0, len(results))
	for _, item := range results {
		values = append(values, pick(item))
	}
	return values
}

func percentile(values []time.Duration, fraction float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	index := int(float64(len(values))*fraction + 0.9999)
	if index < 1 {
		index = 1
	}
	if index > len(values) {
		index = len(values)
	}
	return values[index-1]
}
