// Command video-relay-check checks the complete authenticated relay route,
// including an HTTPS request by the worker to OpenAI file storage.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videorelay"
)

func main() {
	config := flag.String("config", os.Getenv("GATEWAY_CODEX_VIDEO_RELAY_CONFIG"), "private relay configuration")
	count := flag.Int("count", 1, "number of checks")
	interval := flag.Duration("interval", time.Minute, "pause between checks")
	source := flag.String("source-file", "", "inspect a signed TOS URL from a private file instead")
	flag.Parse()
	if *count < 1 || *interval < time.Second {
		flag.Usage()
		os.Exit(2)
	}
	c, err := videorelay.Load(*config)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	failed := 0
	for i := 0; i < *count; i++ {
		if i != 0 {
			time.Sleep(*interval)
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		if *source == "" {
			err = c.Health(ctx)
		} else {
			raw, readErr := os.ReadFile(*source)
			u, parseErr := url.Parse(strings.TrimSpace(string(raw)))
			if readErr != nil || parseErr != nil || !c.Allows(u) {
				cancel()
				fmt.Fprintln(os.Stderr, "invalid TOS source")
				os.Exit(2)
			}
			_, err = c.Inspect(ctx, u)
		}
		cancel()
		status := "ok"
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			status = "error"
			failed++
		}
		fmt.Printf("%s check=%d status=%s latency_ms=%d\n", start.UTC().Format(time.RFC3339), i+1, status, time.Since(start).Milliseconds())
	}
	if failed > 0 {
		os.Exit(1)
	}
}
