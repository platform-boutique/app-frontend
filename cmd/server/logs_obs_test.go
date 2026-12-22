package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	stdlog "log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pkgerrors "github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"frontend/internal/obs"
)

const (
	testTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	testSpanID  = "00f067aa0ba902b7"
)

func jsonLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, ln := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if ln == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("log line is not JSON: %v: %s", err, ln)
		}
		out = append(out, m)
	}
	return out
}

func spanContext(t *testing.T) context.Context {
	t.Helper()
	tid, _ := trace.TraceIDFromHex(testTraceID)
	sid, _ := trace.SpanIDFromHex(testSpanID)
	return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled}))
}

// A handler logs through the logger it finds in the request context (the way every handler does). Inside a
// span the line carries trace_id, span_id and request_id (the same id the error page footer shows); outside
// one the ids are absent. The raw session id never appears, only its fingerprint.
func TestRequestLogsCarryTraceIDs(t *testing.T) {
	var buf bytes.Buffer
	l := logrus.New()
	l.SetFormatter(obs.NewFormatter("frontend", "test"))
	l.SetOutput(&buf)

	var seenReqID string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenReqID, _ = r.Context().Value(ctxKeyRequestID{}).(string)
		log := r.Context().Value(ctxKeyLog{}).(logrus.FieldLogger)
		log.WithField("error", errors.New("backend down")).Warn("something failed")
	})
	h := ensureSessionID(&logHandler{log: l, next: next})

	req := httptest.NewRequest(http.MethodGet, "/cart", nil).WithContext(spanContext(t))
	req.AddCookie(&http.Cookie{Name: cookieSessionID, Value: "secret-session-value"})
	h.ServeHTTP(httptest.NewRecorder(), req)

	lines := jsonLines(t, &buf)
	if len(lines) != 2 { // the handler's line and "request complete" (the Debug "request started" is below Info)
		t.Fatalf("got %d lines: %s", len(lines), buf.String())
	}
	for _, m := range lines {
		if m["trace_id"] != testTraceID || m["span_id"] != testSpanID || m["request_id"] != seenReqID || seenReqID == "" {
			t.Errorf("line without the request's ids: %v", m)
		}
		if m["service"] != "frontend" || m["version"] != "test" {
			t.Errorf("service/version missing: %v", m)
		}
		if m["session"] == "secret-session-value" || m["session"] == nil {
			t.Errorf("session must be a fingerprint, got %v", m["session"])
		}
	}
	if lines[0]["error"] != "backend down" || lines[0]["severity"] != "warning" {
		t.Errorf("error field/severity: %v", lines[0])
	}
	if lines[1]["message"] != "request complete" || lines[1]["http.resp.status"] != float64(200) {
		t.Errorf("access line: %v", lines[1])
	}
	if strings.Contains(buf.String(), "secret-session-value") {
		t.Error("the raw session id was logged")
	}

	buf.Reset()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/cart", nil)) // no span
	for _, m := range jsonLines(t, &buf) {
		if _, ok := m["trace_id"]; ok {
			t.Errorf("trace_id outside a span: %v", m)
		}
		if _, ok := m["span_id"]; ok {
			t.Errorf("span_id outside a span: %v", m)
		}
		if m["request_id"] == nil {
			t.Errorf("request_id is there without a span: %v", m)
		}
	}
}

// Assets and probes would flood the log: their access line stays at Debug.
func TestAccessLineOfStaticPathsIsDebug(t *testing.T) {
	var buf bytes.Buffer
	l := logrus.New()
	l.SetFormatter(obs.NewFormatter("frontend", "test"))
	l.SetOutput(&buf)
	h := &logHandler{log: l, next: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/static/styles/styles.css", nil))
	if buf.Len() != 0 {
		t.Errorf("static request logged at info: %s", buf.String())
	}
}

func TestScrubLogText(t *testing.T) {
	cases := map[string]string{
		"rpc error: user ada@example.com not found":      "rpc error: user [email] not found",
		"card 4242 4242 4242 4242 declined":              "card [number] declined",
		"card 4242-4242-4242-4242 declined":              "card [number] declined",
		"order 1234 failed with code 14":                 "order 1234 failed with code 14",
		"deadline exceeded after 5s calling cart:7070":   "deadline exceeded after 5s calling cart:7070",
		"no personal data here":                          "no personal data here",
		"two: a.b@c.io and x+y@sub.example.org together": "two: [email] and [email] together",
	}
	for in, want := range cases {
		if got := scrubLogText(in); got != want {
			t.Errorf("scrubLogText(%q) = %q, want %q", in, got, want)
		}
	}
}

// The error path logs the (scrubbed) error, never the raw e-mail the backend echoed.
func TestRenderErrorLogScrubsPII(t *testing.T) {
	var buf bytes.Buffer
	l := logrus.New()
	l.SetFormatter(obs.NewFormatter("frontend", "test"))
	l.SetOutput(&buf)
	fe := &frontendServer{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	fe.renderHTTPError(l.WithContext(spanContext(t)), r, w, errors.New("user ada@example.com is locked"), http.StatusBadRequest)
	if strings.Contains(buf.String(), "ada@example.com") {
		t.Fatalf("e-mail address in the log: %s", buf.String())
	}
	lines := jsonLines(t, &buf)
	if len(lines) == 0 || lines[0]["trace_id"] != testTraceID || lines[0]["error"] != "user [email] is locked" {
		t.Fatalf("log: %v", lines)
	}
}

// F3: the path of a request is visitor input; an e-mail address in it, plain or percent-encoded once or twice, never
// reaches the access line. An ordinary path is logged as it is.
func TestRequestPathIsScrubbedInTheAccessLine(t *testing.T) {
	for path, want := range map[string]string{
		"/product/OLJCESPC7Z":                 "/product/OLJCESPC7Z",
		"/product/jane.doe@example.com":       "/product/[email]",
		"/product/jane.doe%40example.com":     "/product/[email]", // %40 sent: the decoded path has the @
		"/product/jane.doe%2540example.com":   "/product/[email]", // %2540 sent: the decoded path still has %40
		"/product/jane.doe%252540example.com": "/product/[email]", // and once more
		"/orders/4111111111111111":            "/orders/[number]",
	} {
		var buf bytes.Buffer
		l := logrus.New()
		l.SetFormatter(obs.NewFormatter("frontend", "test"))
		l.SetOutput(&buf)
		h := &logHandler{log: l, next: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))

		lines := jsonLines(t, &buf)
		if len(lines) != 1 || lines[0]["message"] != "request complete" {
			t.Fatalf("%s: %s", path, buf.String())
		}
		if got := lines[0]["http.req.path"]; got != want {
			t.Errorf("%s: logged path %v, want %s", path, got, want)
		}
		if strings.Contains(buf.String(), "jane") || strings.Contains(buf.String(), "4111") {
			t.Errorf("%s: visitor input in the log: %s", path, buf.String())
		}
	}
}

func TestScrubLogTextEncodedAt(t *testing.T) {
	for in, want := range map[string]string{
		"user a.b+c@example.org refused": "user [email] refused",
		"user a.b%40example.org refused": "user [email] refused",
		"user a.b%2540example.org gone":  "user [email] gone",
		"100%40 off, call 5 times":       "100%40 off, call 5 times", // no domain after the %40: not an address
	} {
		if got := scrubLogText(in); got != want {
			t.Errorf("scrubLogText(%q) = %q, want %q", in, got, want)
		}
	}
}

// F7: a failure of ours is logged with its stack in the "stack" field; "error" is the one-line message. An error
// without a stack has no such field. The visitor sees neither.
func TestRequestErrorLogsTheStackInItsOwnField(t *testing.T) {
	var buf bytes.Buffer
	l := logrus.New()
	l.SetFormatter(obs.NewFormatter("frontend", "test"))
	l.SetOutput(&buf)
	fe := &frontendServer{}
	render := func(err error) map[string]any {
		buf.Reset()
		rr := httptest.NewRecorder()
		fe.renderHTTPError(l, httptest.NewRequest(http.MethodGet, "/", nil), rr, err, http.StatusInternalServerError)
		assertNoLeak(t, rr.Body.String(), "goroutine", "logs_obs_test.go", "jane@example.com")
		lines := jsonLines(t, &buf)
		if len(lines) != 1 {
			t.Fatalf("got %d lines: %s", len(lines), buf.String())
		}
		return lines[0]
	}

	m := render(pkgerrors.Wrap(pkgerrors.New("db down for jane@example.com"), "load the thing"))
	if m["error"] != "load the thing: db down for [email]" || m["severity"] != "error" || m["message"] != "request error" {
		t.Errorf("error line: %v", m)
	}
	stack, _ := m["stack"].(string)
	if !strings.Contains(stack, "TestRequestErrorLogsTheStackInItsOwnField") || !strings.Contains(stack, "logs_obs_test.go") || !strings.Contains(stack, "\n") {
		t.Errorf("stack field: %q", m["stack"])
	}
	if strings.Contains(m["error"].(string), "logs_obs_test.go") {
		t.Errorf("the stack is still in the error field: %q", m["error"])
	}

	m = render(status.Error(codes.Internal, "backend broke"))
	if _, has := m["stack"]; has {
		t.Errorf("an error without a stack has no stack field: %v", m)
	}
}

// lockedBuf is a log sink for tests whose server goroutine writes while the test reads.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuf) lines(t *testing.T) []map[string]any {
	return jsonLines(t, bytes.NewBufferString(l.String()))
}

// F8: a handler panic is one JSON line with the stack and a 500; the server goes on. net/http's own multi-line
// print is not used, and the "request complete" line shows the 500 with the request's ids.
func TestHandlerPanicIsOneJSONLineAnd500(t *testing.T) {
	var buf lockedBuf
	l := logrus.New()
	l.SetFormatter(obs.NewFormatter("frontend", "test"))
	l.SetOutput(&buf)
	var served int
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		if r.URL.Path == "/boom" {
			var m map[string]int
			m["x"] = 1 // assignment to entry in nil map
		}
		_, _ = w.Write([]byte("fine"))
	})
	srv := httptest.NewUnstartedServer(&logHandler{log: l, next: recoverPanics(next)})
	srv.Config.ErrorLog = stdlog.New(&buf, "", 0) // what net/http would print for a handler panic it recovers itself
	srv.Start()
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/boom")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), msgServerError) || strings.Contains(string(body), "nil map") {
		t.Errorf("answer: %d %q", resp.StatusCode, body)
	}
	resp, err = http.Get(srv.URL + "/ok") // the server survived
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "fine" {
		t.Errorf("after the panic: %d %q", resp.StatusCode, body)
	}

	lines := buf.lines(t) // every line, also the ones of net/http, must be JSON
	var panicLine, complete map[string]any
	for _, m := range lines {
		switch {
		case m["message"] == "panic in a request handler":
			panicLine = m
		case m["message"] == "request complete" && m["http.req.path"] == "/boom":
			complete = m
		}
	}
	if panicLine == nil || complete == nil {
		t.Fatalf("lines: %s", buf.String())
	}
	if panicLine["severity"] != "error" || !strings.Contains(panicLine["error"].(string), "assignment to entry in nil map") || panicLine["request_id"] == nil {
		t.Errorf("panic line: %v", panicLine)
	}
	if stack, _ := panicLine["stack"].(string); !strings.Contains(stack, "TestHandlerPanicIsOneJSONLineAnd500") || !strings.Contains(stack, "\n") {
		t.Errorf("stack: %q", panicLine["stack"])
	}
	if complete["http.resp.status"] != float64(500) || complete["request_id"] != panicLine["request_id"] {
		t.Errorf("request complete: %v", complete)
	}
}

// With the answer already begun a 500 cannot replace it: the connection is cut (the client sees an error, not a
// half page that looks whole), the panic is logged once, and http.ErrAbortHandler is passed on without a line.
func TestHandlerPanicAfterTheAnswerBeganCutsTheConnection(t *testing.T) {
	var buf lockedBuf
	l := logrus.New()
	l.SetFormatter(obs.NewFormatter("frontend", "test"))
	l.SetOutput(&buf)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("part"))
		if r.URL.Path == "/abort" {
			panic(http.ErrAbortHandler)
		}
		panic("late")
	})
	srv := httptest.NewUnstartedServer(&logHandler{log: l, next: recoverPanics(next)})
	srv.Config.ErrorLog = stdlog.New(io.Discard, "", 0)
	srv.Start()
	defer srv.Close()
	for _, path := range []string{"/late", "/abort"} {
		buf.Reset()
		resp, err := http.Get(srv.URL + path)
		if err == nil {
			_, err = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
		}
		if err == nil {
			t.Errorf("%s: the client read the truncated answer without an error", path)
		}
		panics := strings.Count(buf.String(), "panic in a request handler")
		if want := map[string]int{"/late": 1, "/abort": 0}[path]; panics != want {
			t.Errorf("%s: %d panic lines, want %d: %s", path, panics, want, buf.String())
		}
	}
}

// newHandler puts the recovery inside the logging: the whole stack turns a panic of a route into a 500.
func TestNewHandlerRecoversFromAPanickingRoute(t *testing.T) {
	var buf bytes.Buffer
	l := logrus.New()
	l.SetFormatter(obs.NewFormatter("frontend", "test"))
	l.SetOutput(&buf)
	h := newHandler(&frontendServer{}, l) // no backend connection at all: /product-meta/x dereferences a nil one
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/product-meta/x", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status %d: %s", rr.Code, buf.String())
	}
	found := false
	for _, m := range jsonLines(t, &buf) {
		if m["message"] == "panic in a request handler" && strings.Contains(m["stack"].(string), "\n") {
			found = true
		}
	}
	if !found {
		t.Errorf("no panic line with a stack: %s", buf.String())
	}
}
