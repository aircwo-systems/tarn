// db-proxy is a transparent TCP proxy for Lambda containers that detects
// PostgreSQL ReadyForQuery ('Z') frames and reports postgres spans to Tarn.
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	listenPort := envOr("TARN_DB_PROXY_PORT", "15432")
	upstreamAddr := os.Getenv("TARN_DB_UPSTREAM")
	if upstreamAddr == "" {
		log.Fatal("[db-proxy] TARN_DB_UPSTREAM not set")
	}
	tarnEndpoint := envOr("AWS_ENDPOINT_URL", "http://host.docker.internal:4566")
	dbName := envOr("TARN_DB_NAME", upstreamAddr)

	ln, err := net.Listen("tcp", ":"+listenPort)
	if err != nil {
		log.Fatalf("[db-proxy] listen error: %v", err)
	}
	log.Printf("[db-proxy] listening on :%s, upstream: %s", listenPort, upstreamAddr)

	var backoff time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			backoff = min(max(backoff*2, 5*time.Millisecond), time.Second)
			log.Printf("[db-proxy] accept error: %v", err)
			time.Sleep(backoff)
			continue
		}
		backoff = 0
		go handleConn(conn, upstreamAddr, tarnEndpoint, dbName)
	}
}

func handleConn(client net.Conn, upstreamAddr, tarnEndpoint, dbName string) {
	defer client.Close()
	upstream, err := net.Dial("tcp", upstreamAddr)
	if err != nil {
		log.Printf("[db-proxy] dial %s error: %v", upstreamAddr, err)
		reportSpan(tarnEndpoint, dbName, 0, "error")
		return
	}
	defer upstream.Close()

	var (
		mu         sync.Mutex
		readyCount int
		queryStart time.Time
	)
	onQuery := func() {
		mu.Lock()
		if queryStart.IsZero() {
			queryStart = time.Now()
		}
		mu.Unlock()
	}
	onReady := func(txStatus byte) {
		mu.Lock()
		readyCount++
		if readyCount == 1 || queryStart.IsZero() {
			mu.Unlock()
			return
		}
		dur := time.Since(queryStart).Milliseconds()
		queryStart = time.Time{}
		mu.Unlock()
		status := "ok"
		if txStatus == 'E' {
			status = "error"
		}
		go reportSpan(tarnEndpoint, dbName, dur, status)
	}

	done := make(chan struct{}, 2)
	go func() {
		if err := forwardFrames(client, upstream, true, func(t byte, _ []byte) {
			if t == 'Q' || t == 'P' || t == 'B' {
				onQuery()
			}
		}); err != nil && err != io.EOF {
			log.Printf("[db-proxy] client parse error: %v", err)
		}
		done <- struct{}{}
	}()
	go func() {
		if err := parseBackend(upstream, client, onReady); err != nil && err != io.EOF {
			log.Printf("[db-proxy] parse error: %v", err)
		}
		done <- struct{}{}
	}()
	<-done
}

func parseBackend(src io.Reader, dst io.Writer, onReady func(byte)) error {
	var first [1]byte
	if _, err := io.ReadFull(src, first[:]); err != nil {
		return err
	}
	onMsg := func(t byte, body []byte) {
		if t == 'Z' && len(body) >= 1 {
			onReady(body[0])
		}
	}
	switch first[0] {
	case 'S':
		if _, err := dst.Write(first[:]); err != nil {
			return err
		}
		_, err := io.Copy(dst, src)
		return err
	case 'N':
		if _, err := dst.Write(first[:]); err != nil {
			return err
		}
		return forwardFrames(src, dst, false, onMsg)
	default:
		return forwardFrames(io.MultiReader(bytes.NewReader(first[:]), src), dst, false, onMsg)
	}
}

func copyN(src io.Reader, dst io.Writer, buf []byte, n int) ([]byte, error) {
	if n <= 0 {
		return buf[:0], nil
	}
	if cap(buf) < n {
		buf = make([]byte, n)
	}
	buf = buf[:n]
	if _, err := io.ReadFull(src, buf); err != nil {
		return buf, err
	}
	_, err := dst.Write(buf)
	return buf, err
}

func forwardFrames(src io.Reader, dst io.Writer, allowStartup bool, onFrame func(byte, []byte)) error {
	hdr := make([]byte, 5)
	body := make([]byte, 0, 4096)
	for {
		if _, err := io.ReadFull(src, hdr[:1]); err != nil {
			return err
		}
		if allowStartup && hdr[0] == 0 {
			if _, err := io.ReadFull(src, hdr[1:4]); err != nil {
				return err
			}
			if _, err := dst.Write(hdr[:4]); err != nil {
				return err
			}
			var err error
			if body, err = copyN(src, dst, body, int(binary.BigEndian.Uint32(hdr[:4]))-4); err != nil {
				return err
			}
			continue
		}
		if _, err := io.ReadFull(src, hdr[1:5]); err != nil {
			return err
		}
		if _, err := dst.Write(hdr); err != nil {
			return err
		}
		bodyLen := int(binary.BigEndian.Uint32(hdr[1:5])) - 4
		if bodyLen < 0 {
			_, err := io.Copy(dst, src)
			return err
		}
		var err error
		if body, err = copyN(src, dst, body, bodyLen); err != nil {
			return err
		}
		onFrame(hdr[0], body)
	}
}

var telemetryClient = &http.Client{Timeout: 2 * time.Second}

func reportSpan(endpoint, dbName string, durationMs int64, status string) {
	body, _ := json.Marshal(map[string]any{"name": dbName, "durationMs": durationMs, "status": status})
	resp, err := telemetryClient.Post(fmt.Sprintf("%s/_tarn/telemetry/db", endpoint), "application/json", bytes.NewReader(body))
	if err != nil {
		log.Printf("[db-proxy] report span error: %v", err)
		return
	}
	resp.Body.Close()
}
