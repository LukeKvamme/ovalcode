package llm

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"ovalcode/internal/config"
)

// newStreamingHTTPClient builds an HTTP client suitable for local & cloud LLM streaming:
// short TCP dial timeout, generous first-token header wait, and NO total request timeout.
func newStreamingHTTPClient(t config.TimeoutsConfig) *http.Client {
	dialTimeout := time.Duration(t.DialSeconds) * time.Second
	if dialTimeout <= 0 {
		dialTimeout = time.Duration(config.DefaultDialTimeoutSec) * time.Second
	}
	headerTimeout := time.Duration(t.FirstTokenSeconds) * time.Second
	if headerTimeout <= 0 {
		headerTimeout = time.Duration(config.DefaultFirstTokenSec) * time.Second
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: headerTimeout,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   dialTimeout,
		ExpectContinueTimeout: 2 * time.Second,
	}

	return &http.Client{Transport: transport}
}

// scanLinesWithIdleTimeout reads newline-delimited lines from r while enforcing a per-line
// idle timeout so stalled local inference streams fail cleanly instead of hanging forever.
func scanLinesWithIdleTimeout(ctx context.Context, r io.ReadCloser, idleTimeout time.Duration, onLine func(line string) error) error {
	if idleTimeout <= 0 {
		idleTimeout = time.Duration(config.DefaultStreamIdleSec) * time.Second
	}

	type readResult struct {
		line string
		err  error
	}

	lineCh := make(chan readResult, 1)
	done := make(chan struct{})
	defer close(done)

	go func() {
		reader := bufio.NewReaderSize(r, 64*1024)
		for {
			line, err := reader.ReadString('\n')
			select {
			case lineCh <- readResult{line: line, err: err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	timer := time.NewTimer(idleTimeout)
	defer timer.Stop()

	for {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(idleTimeout)

		select {
		case <-ctx.Done():
			_ = r.Close()
			return ctx.Err()
		case <-timer.C:
			_ = r.Close()
			return fmt.Errorf("LLM stream idle timeout after %s", idleTimeout)
		case res := <-lineCh:
			if res.line != "" {
				trimmed := strings.TrimRight(res.line, "\r\n")
				if err := onLine(trimmed); err != nil {
					_ = r.Close()
					return err
				}
			}
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return nil
				}
				return res.err
			}
		}
	}
}

func readErrorSnippet(r io.Reader) string {
	data, err := io.ReadAll(io.LimitReader(r, 4096))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func applyExtraHeaders(req *http.Request, headers map[string]string) {
	for k, v := range headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
}

func sendEvent(ctx context.Context, ch chan<- StreamEvent, ev StreamEvent) bool {
	select {
	case ch <- ev:
		return true
	case <-ctx.Done():
		return false
	}
}
