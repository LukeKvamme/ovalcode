package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/version"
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

// providerErrorPayload decodes structured JSON errors returned by OpenRouter, OpenAI,
// Anthropic, and Ollama APIs.
type providerErrorDetail struct {
	Code     json.RawMessage `json:"code"`
	Type     string          `json:"type"`
	Message  string          `json:"message"`
	Metadata *struct {
		ProviderName string `json:"provider_name"`
		Raw          string `json:"raw"`
	} `json:"metadata"`
}

// formatProviderHTTPError parses structured JSON error responses (OpenRouter, OpenAI,
// Anthropic, Ollama) and formats a concise, human-readable error containing the HTTP
// status code, upstream provider name (if any), error message, and Retry-After hint.
func formatProviderHTTPError(dialect string, statusCode int, body string, headers http.Header) error {
	statusText := http.StatusText(statusCode)
	retryHint := ""
	if headers != nil {
		if ra := strings.TrimSpace(headers.Get("Retry-After")); ra != "" {
			if _, err := strconv.Atoi(ra); err == nil {
				retryHint = fmt.Sprintf(" (retry after %ss)", ra)
			} else {
				retryHint = fmt.Sprintf(" (retry after %s)", ra)
			}
		}
	}

	rawBody := strings.TrimSpace(body)
	if rawBody == "" {
		if statusText != "" {
			return fmt.Errorf("LLM error %d (%s)%s", statusCode, statusText, retryHint)
		}
		return fmt.Errorf("LLM error %d (%s)%s", statusCode, dialect, retryHint)
	}

	// Attempt 1: nested {"error": {...}} (OpenRouter, OpenAI, Anthropic).
	var nested struct {
		Error   *providerErrorDetail `json:"error"`
		Message string               `json:"message"`
	}
	if err := json.Unmarshal([]byte(rawBody), &nested); err == nil && nested.Error != nil {
		return formatParsedError("LLM error", statusCode, statusText, nested.Error, retryHint)
	}

	// Attempt 2: flat {"error": "string"} (Ollama and some OpenAI-compat servers).
	var flat struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(rawBody), &flat); err == nil {
		msg := strings.TrimSpace(flat.Error)
		if msg == "" {
			msg = strings.TrimSpace(flat.Message)
		}
		if msg != "" {
			label := statusText
			if label == "" {
				label = dialect
			}
			return fmt.Errorf("LLM error %d (%s): %s%s", statusCode, label, compactErrorText(msg, 320), retryHint)
		}
	}

	// Fallback: non-JSON text/HTML body.
	label := statusText
	if label == "" {
		label = dialect
	}
	return fmt.Errorf("LLM error %d (%s): %s%s", statusCode, label, compactErrorText(rawBody, 320), retryHint)
}

// formatProviderStreamError formats a mid-stream SSE error payload (such as OpenRouter
// emitting HTTP 200 followed by an SSE `{"error":{"code":429,...}}` chunk).
func formatProviderStreamError(dialect string, detail *providerErrorDetail) error {
	if detail == nil {
		return fmt.Errorf("LLM stream error (%s): unknown error", dialect)
	}
	codeNum, codeStr := parseRawCode(detail.Code)
	statusText := ""
	if codeNum > 0 {
		statusText = http.StatusText(codeNum)
	}
	if codeNum == 0 && codeStr != "" && detail.Type == "" {
		detail = &providerErrorDetail{
			Type:     codeStr,
			Message:  detail.Message,
			Metadata: detail.Metadata,
		}
	}
	return formatParsedError("LLM stream error", codeNum, statusText, detail, "")
}

func formatParsedError(prefix string, code int, statusText string, d *providerErrorDetail, suffix string) error {
	if code == 0 {
		if n, _ := parseRawCode(d.Code); n > 0 {
			code = n
			if statusText == "" {
				statusText = http.StatusText(code)
			}
		}
	}

	var hdr strings.Builder
	hdr.WriteString(prefix)
	if code > 0 {
		fmt.Fprintf(&hdr, " %d", code)
	}
	tag := strings.TrimSpace(d.Type)
	if tag == "" {
		tag = statusText
	}
	if tag != "" {
		fmt.Fprintf(&hdr, " (%s)", tag)
	}
	if d.Metadata != nil && strings.TrimSpace(d.Metadata.ProviderName) != "" {
		fmt.Fprintf(&hdr, " [%s]", strings.TrimSpace(d.Metadata.ProviderName))
	}

	msg := strings.TrimSpace(d.Message)
	if d.Metadata != nil && strings.TrimSpace(d.Metadata.Raw) != "" {
		rawDetail := unwrapNestedRawError(d.Metadata.Raw)
		if rawDetail != "" && !strings.Contains(strings.ToLower(msg), strings.ToLower(rawDetail)) {
			if msg != "" {
				msg += " — " + rawDetail
			} else {
				msg = rawDetail
			}
		}
	}
	if msg == "" {
		msg = "unknown provider error"
	}
	return fmt.Errorf("%s: %s%s", hdr.String(), compactErrorText(msg, 360), suffix)
}

func parseRawCode(raw json.RawMessage) (int, string) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, ""
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n, ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		str = strings.TrimSpace(str)
		if n, err := strconv.Atoi(str); err == nil {
			return n, ""
		}
		return 0, str
	}
	return 0, ""
}

// unwrapNestedRawError extracts a clean message from OpenRouter's metadata.raw field,
// which is frequently itself a JSON-encoded error string from the upstream provider.
func unwrapNestedRawError(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var nested struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if err := json.Unmarshal([]byte(trimmed), &nested); err == nil {
		if nested.Error != nil && strings.TrimSpace(nested.Error.Message) != "" {
			return compactErrorText(nested.Error.Message, 220)
		}
		if strings.TrimSpace(nested.Message) != "" {
			return compactErrorText(nested.Message, 220)
		}
		if strings.TrimSpace(nested.Detail) != "" {
			return compactErrorText(nested.Detail, 220)
		}
	}
	return compactErrorText(trimmed, 220)
}

func compactErrorText(s string, maxLen int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxLen > 3 && len(s) > maxLen {
		return s[:maxLen-1] + "…"
	}
	return s
}

func applyExtraHeaders(req *http.Request, headers map[string]string) {
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", version.UserAgent())
	}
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
