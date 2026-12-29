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
	source := flag.String("source-file", "", "check the source via a URL in a private file, without contacting OpenAI")
	group := flag.Int64("group-id", 0, "authorized isolated group for an unsigned TOS or public HTTPS source")
	full := flag.Bool("read-all", false, "verify the complete source read in the function, without uploading")
	flag.Parse()
	if *count < 1 || *interval < time.Second || *group < 0 || (*group != 0 && *source == "") || (*full && (*group == 0 || *count != 1)) {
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
		timeout := 25 * time.Second
		if *source != "" {
			timeout = 425 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		if *source == "" {
			err = c.Health(ctx)
		} else {
			raw, readErr := os.ReadFile(*source)
			u, parseErr := url.Parse(strings.TrimSpace(string(raw)))
			groupSource := c.AllowsIAM(u, *group) || c.AllowsPublic(u, *group)
			if readErr != nil || parseErr != nil || (!groupSource && (*full || !c.Allows(u))) {
				cancel()
				fmt.Fprintln(os.Stderr, "invalid video source")
				os.Exit(2)
			}
			var object *videorelay.Object
			object, err = c.InspectForGroup(ctx, u, *group)
			if err == nil && *full {
				err = object.VerifyRead(ctx)
			}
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
