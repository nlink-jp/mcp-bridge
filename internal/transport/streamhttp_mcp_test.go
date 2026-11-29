package transport

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests pin ADR-0008 §3–§5: the protocol headers derived from each
// body, what the Tracker learns from the answers, and the answers mcp-bridge
// synthesizes. Expected values come from the MCP 2026-07-28 streamable-http
// specification and the ADR, not from nlink-jp/mcp's code.

const modernMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"}}`

// toolsWithOwnerMark is a modern tools/list result: get_repo mirrors its
// owner argument into Mcp-Param-Owner.
const toolsWithOwnerMark = `{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","ttlMs":1000,"cacheScope":"private","tools":[` +
	`{"name":"get_repo","inputSchema":{"type":"object","properties":{"owner":{"type":"string","x-mcp-header":"Owner"},"repo":{"type":"string"}}}}]}}`

// seen is one request the fake upstream received.
type seen struct {
	method string
	header http.Header
	body   string
}

// recorder is an upstream that records what it receives and answers with
// answer(body).
type recorder struct {
	mu   sync.Mutex
	reqs []seen
}

func (rec *recorder) server(t *testing.T, answer func(w http.ResponseWriter, body string)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, seen{method: r.Method, header: r.Header.Clone(), body: string(b)})
		rec.mu.Unlock()
		answer(w, string(b))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (rec *recorder) last() seen {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.reqs[len(rec.reqs)-1]
}

func (rec *recorder) count() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.reqs)
}

// idOf reads a request body's id, for echoing it back.
func idOf(body string) string {
	var m struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal([]byte(body), &m)
	return string(m.ID)
}

func jsonAnswer(w http.ResponseWriter, s string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, s)
}

func TestLegacyRequestsCarryTheNegotiatedVersion(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, body string) {
		if strings.Contains(body, `"initialize"`) {
			jsonAnswer(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"s","version":"1"}}}`)
			return
		}
		jsonAnswer(w, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[]}}`, idOf(body)))
	})
	tr, _ := NewHTTP(srv.URL)
	defer tr.Close()

	if err := tr.Send([]byte(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)); err != nil {
		t.Fatal(err)
	}
	receiveWithin(t, tr, time.Second)
	if v := rec.last().header.Get("MCP-Protocol-Version"); v != "" {
		t.Errorf("initialize itself carried MCP-Protocol-Version %q", v)
	}
	if err := tr.Send([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)); err != nil {
		t.Fatal(err)
	}
	receiveWithin(t, tr, time.Second)
	if v := rec.last().header.Get("MCP-Protocol-Version"); v != "2025-06-18" {
		t.Errorf("a legacy request after initialize carried MCP-Protocol-Version %q, want 2025-06-18", v)
	}
	if v := rec.last().header.Get("Mcp-Method"); v != "" {
		t.Errorf("a legacy request carried Mcp-Method %q", v)
	}
}

func TestModernToolsCallCarriesTheStandardAndParamHeaders(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, body string) {
		if strings.Contains(body, `"tools/list"`) {
			jsonAnswer(w, fmt.Sprintf(toolsWithOwnerMark, idOf(body)))
			return
		}
		jsonAnswer(w, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","content":[]}}`, idOf(body)))
	})
	tr, _ := NewHTTP(srv.URL, WithHeaders(map[string]string{"Mcp-Method": "configured"}))
	defer tr.Close()

	if err := tr.Send([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + modernMeta + `}}`)); err != nil {
		t.Fatal(err)
	}
	receiveWithin(t, tr, time.Second)
	if got := rec.last().header; got.Get("Mcp-Method") != "tools/list" || got.Get("MCP-Protocol-Version") != "2026-07-28" {
		t.Errorf("modern tools/list headers: %v", got)
	}

	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_repo","arguments":{"owner":"nlink-jp","repo":"x"},` + modernMeta + `}}`
	if err := tr.Send([]byte(call)); err != nil {
		t.Fatal(err)
	}
	receiveWithin(t, tr, time.Second)
	h := rec.last().header
	for name, want := range map[string]string{
		"MCP-Protocol-Version": "2026-07-28",
		"Mcp-Method":           "tools/call",
		"Mcp-Name":             "get_repo",
		"Mcp-Param-Owner":      "nlink-jp",
	} {
		if got := h.Get(name); got != want {
			t.Errorf("%s = %q, want %q (a configured header must not win)", name, got, want)
		}
	}
	if len(h.Values("Mcp-Method")) != 1 {
		t.Errorf("Mcp-Method sent %d times", len(h.Values("Mcp-Method")))
	}

	// An argument with no value gets no header.
	noOwner := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_repo","arguments":{"repo":"x"},` + modernMeta + `}}`
	if err := tr.Send([]byte(noOwner)); err != nil {
		t.Fatal(err)
	}
	receiveWithin(t, tr, time.Second)
	if v, ok := rec.last().header["Mcp-Param-Owner"]; ok {
		t.Errorf("an absent argument was mirrored: %v", v)
	}
}

// Marks learned from an SSE answer count as much as from a JSON one.
func TestMarksAreLearnedFromAnSSEAnswer(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, body string) {
		if strings.Contains(body, `"tools/list"`) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: "+toolsWithOwnerMark+"\n\n", idOf(body))
			return
		}
		jsonAnswer(w, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","content":[]}}`, idOf(body)))
	})
	tr, _ := NewHTTP(srv.URL)
	defer tr.Close()

	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + modernMeta + `}}`))
	receiveWithin(t, tr, time.Second)
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_repo","arguments":{"owner":"o"},` + modernMeta + `}}`))
	receiveWithin(t, tr, time.Second)
	if got := rec.last().header.Get("Mcp-Param-Owner"); got != "o" {
		t.Errorf("Mcp-Param-Owner = %q after an SSE tools/list, want o", got)
	}
}

// A tool whose mark is invalid is removed from a modern tools/list result
// (a MUST of the specification); the other tools and keys stay.
func TestToolWithAnInvalidMarkIsRemoved(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, body string) {
		jsonAnswer(w, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","ttlMs":1000,"cacheScope":"private","nextCursor":"c2","tools":[`+
			`{"name":"good","inputSchema":{"type":"object","properties":{"a":{"type":"string","x-mcp-header":"A"}}}},`+
			`{"name":"bad","inputSchema":{"type":"object","properties":{"a":{"type":"object","x-mcp-header":"A"}}}}]}}`, idOf(body)))
	})
	var logs syncBuffer
	tr, _ := NewHTTP(srv.URL, WithLogs(&logs))
	defer tr.Close()

	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + modernMeta + `}}`))
	got := receiveWithin(t, tr, time.Second)
	if strings.Contains(got, `"bad"`) || !strings.Contains(got, `"good"`) {
		t.Errorf("tools/list after filtering: %s", got)
	}
	for _, key := range []string{`"nextCursor":"c2"`, `"ttlMs":1000`, `"cacheScope":"private"`, `"resultType":"complete"`} {
		if !strings.Contains(got, key) {
			t.Errorf("filtering lost %s: %s", key, got)
		}
	}
	if !strings.Contains(logs.String(), `removed tool "bad"`) {
		t.Errorf("the removal was not logged: %q", logs.String())
	}
}

// Classify's table, through the transport.
func TestNonSuccessAnswersAreAnsweredUnderTheRequestsID(t *testing.T) {
	cases := []struct {
		name   string
		answer func(w http.ResponseWriter)
		want   []string
	}{
		{"empty 400", func(w http.ResponseWriter) { w.WriteHeader(400) }, []string{`"id":9`, "-32603", "400"}},
		{"400 with id null", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"no session"}}`)
		}, []string{`"id":9`, "-32600", "no session"}},
		{"2xx that is not JSON", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, "<html>oops</html>")
		}, []string{`"id":9`, "-32603", "not JSON"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var rec recorder
			srv := rec.server(t, func(w http.ResponseWriter, _ string) { c.answer(w) })
			tr, _ := NewHTTP(srv.URL)
			defer tr.Close()
			if err := tr.Send([]byte(`{"jsonrpc":"2.0","id":9,"method":"tools/list"}`)); err != nil {
				t.Fatal(err)
			}
			got := receiveWithin(t, tr, time.Second)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("answer %q lacks %s", got, w)
				}
			}
		})
	}
}

func TestOversizedAnswersAreAnswered(t *testing.T) {
	big := strings.Repeat("a", maxMessageBytes)
	cases := []struct {
		name   string
		answer func(w http.ResponseWriter)
	}{
		{"JSON body", func(w http.ResponseWriter) {
			jsonAnswer(w, `{"jsonrpc":"2.0","id":5,"result":{"x":"`+big+`"}}`)
		}},
		{"SSE line", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+big+"\n\n")
		}},
		{"SSE event", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			half := big[:maxMessageBytes/2+16]
			fmt.Fprint(w, "data: "+half+"\ndata: "+half+"\n\n")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var rec recorder
			srv := rec.server(t, func(w http.ResponseWriter, _ string) { c.answer(w) })
			tr, _ := NewHTTP(srv.URL)
			defer tr.Close()
			if err := tr.Send([]byte(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"x"}}`)); err != nil {
				t.Fatal(err)
			}
			got := receiveWithin(t, tr, 5*time.Second)
			if !strings.Contains(got, `"id":5`) || !strings.Contains(got, "-32603") || !strings.Contains(got, "larger than") {
				t.Errorf("answer %q", got[:min(len(got), 300)])
			}
		})
	}
}

func TestABatchIsSentWithoutProtocolHeaders(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, _ string) { w.WriteHeader(202) })
	var logs syncBuffer
	tr, _ := NewHTTP(srv.URL, WithLogs(&logs))
	defer tr.Close()

	if err := tr.Send([]byte(`[{"jsonrpc":"2.0","id":1,"method":"a","params":{` + modernMeta + `}}]`)); err != nil {
		t.Fatal(err)
	}
	if rec.count() != 1 {
		t.Fatalf("the batch was not sent")
	}
	h := rec.last().header
	if h.Get("Mcp-Method") != "" || h.Get("MCP-Protocol-Version") != "" {
		t.Errorf("a batch carried protocol headers: %v", h)
	}
	if !strings.Contains(logs.String(), "batch") {
		t.Errorf("the batch was not logged: %q", logs.String())
	}
}

// A message whose headers cannot be derived is not sent: its request gets
// -32602, and no value appears in the answer.
func TestUnsendableRequestsAreAnsweredWithInvalidParams(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, body string) {
		jsonAnswer(w, fmt.Sprintf(toolsWithOwnerMark, idOf(body)))
	})
	tr, _ := NewHTTP(srv.URL)
	defer tr.Close()
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + modernMeta + `}}`))
	receiveWithin(t, tr, time.Second)
	before := rec.count()

	for _, c := range []struct{ name, body string }{
		{"unmirrorable", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_repo","arguments":{"owner":{"secret":"s3cr3t"}},` + modernMeta + `}}`},
		{"no name", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"arguments":{},` + modernMeta + `}}`},
	} {
		if err := tr.Send([]byte(c.body)); err != nil {
			t.Fatalf("%s: Send: %v", c.name, err)
		}
		got := receiveWithin(t, tr, time.Second)
		if !strings.Contains(got, `"id":2`) || !strings.Contains(got, "-32602") {
			t.Errorf("%s: answer %q", c.name, got)
		}
		if strings.Contains(got, "s3cr3t") {
			t.Errorf("%s: the value reached the answer: %q", c.name, got)
		}
	}
	if rec.count() != before {
		t.Errorf("an unsendable request reached the upstream")
	}
}

// A legacy session's DELETE carries the negotiated version too.
func TestCloseCarriesTheNegotiatedVersion(t *testing.T) {
	deleted := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted <- r.Header.Get("MCP-Protocol-Version")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Mcp-Session-Id", "s1")
		jsonAnswer(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"s","version":"1"}}}`)
	}))
	defer srv.Close()

	tr, _ := NewHTTP(srv.URL)
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`))
	receiveWithin(t, tr, time.Second)
	_ = tr.Close()
	select {
	case v := <-deleted:
		if v != "2025-11-25" {
			t.Errorf("DELETE carried MCP-Protocol-Version %q", v)
		}
	case <-time.After(time.Second):
		t.Fatal("no DELETE")
	}
}

// A legacy upstream refusing the era probe is the normal fallback, and the
// log says so instead of reporting a failure.
func TestALegacyAnswerToTheEraProbeIsLoggedAsTheFallback(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "JSON RPC not handled")
	})
	var logs syncBuffer
	tr, _ := NewHTTP(srv.URL, WithLogs(&logs))
	defer tr.Close()

	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{` + modernMeta + `}}`))
	if got := receiveWithin(t, tr, time.Second); !strings.Contains(got, "-32603") {
		t.Errorf("answer %s", got)
	}
	if !strings.Contains(logs.String(), "a legacy server") || strings.Contains(logs.String(), "answering the request") {
		t.Errorf("log %q", logs.String())
	}
}

// Another request refused the same way is a failure, and the log says so:
// the fallback message is for the era probe alone, which the Tracker names.
func TestARefusalOfAnotherRequestIsNotLoggedAsTheFallback(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "JSON RPC not handled")
	})
	var logs syncBuffer
	tr, _ := NewHTTP(srv.URL, WithLogs(&logs))
	defer tr.Close()

	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + modernMeta + `}}`))
	if got := receiveWithin(t, tr, time.Second); !strings.Contains(got, "-32603") {
		t.Errorf("answer %s", got)
	}
	if strings.Contains(logs.String(), "a legacy server") || !strings.Contains(logs.String(), "answering the request") {
		t.Errorf("log %q", logs.String())
	}
}

// ADR-0008 §11.1: a request that would stay unanswered gets -32603.
func TestRequestsThatWouldStayUnansweredAreAnswered(t *testing.T) {
	cases := []struct {
		name   string
		answer func(w http.ResponseWriter)
	}{
		{"empty 2xx", func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }},
		{"202", func(w http.ResponseWriter) { w.WriteHeader(http.StatusAccepted) }},
		{"stream without the answer", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n")
		}},
		{"stream whose event is not JSON", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: message\ndata: <html>oops</html>\n\n")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var rec recorder
			srv := rec.server(t, func(w http.ResponseWriter, _ string) { c.answer(w) })
			var logs syncBuffer
			tr, _ := NewHTTP(srv.URL, WithLogs(&logs))
			defer tr.Close()
			if err := tr.Send([]byte(`{"jsonrpc":"2.0","id":31,"method":"tools/list"}`)); err != nil {
				t.Fatal(err)
			}
			var got string
			for i := 0; i < 2; i++ { // a progress notification may come first
				got = receiveWithin(t, tr, 2*time.Second)
				if !json.Valid([]byte(got)) {
					t.Fatalf("a message that is not JSON reached the client: %q", got)
				}
				if strings.Contains(got, `"id":31`) {
					break
				}
			}
			if !strings.Contains(got, `"id":31`) || !strings.Contains(got, "-32603") {
				t.Errorf("answer %q", got)
			}
			if strings.Contains(got, "oops") {
				t.Errorf("a non-JSON event reached the client: %q", got)
			}
		})
	}
}

// A notification still gets nothing for a 202.
func TestA202ToANotificationIsNotAnswered(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusAccepted) })
	tr, _ := NewHTTP(srv.URL)
	defer tr.Close()
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	ch := make(chan []byte, 1)
	go func() {
		if m, ok := tr.Receive(); ok {
			ch <- m
		}
	}()
	select {
	case m := <-ch:
		t.Errorf("a notification was answered: %s", m)
	case <-time.After(100 * time.Millisecond):
	}
}

// One event's joined data may be exactly the limit (ADR-0008 §5).
func TestAnEventOfExactlyTheLimitIsDelivered(t *testing.T) {
	head := `{"jsonrpc":"2.0","id":32,`
	tail := `"result":{"x":"` + `"}}`
	pad := strings.Repeat("a", maxMessageBytes-len(head)-1-len(tail))
	second := `"result":{"x":"` + pad + `"}}`
	if len(head)+1+len(second) != maxMessageBytes {
		t.Fatalf("test setup: event is %d bytes", len(head)+1+len(second))
	}
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: "+head+"\ndata: "+second+"\n\n")
	})
	tr, _ := NewHTTP(srv.URL)
	defer tr.Close()
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":32,"method":"tools/list"}`))
	got := receiveWithin(t, tr, 5*time.Second)
	if !strings.Contains(got, `"result"`) || strings.Contains(got, "-32603") {
		t.Errorf("an event of exactly the limit was refused: %q", got[:min(len(got), 200)])
	}
}

// ADR-0008 §11.2: the remaining cases of an unsendable request, and a legacy
// version that cannot go into a header.
func TestPromptsAndResourcesWithoutTheirNameAreNotSent(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, _ string) { w.WriteHeader(500) })
	tr, _ := NewHTTP(srv.URL)
	defer tr.Close()
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":41,"method":"prompts/get","params":{` + modernMeta + `}}`,
		`{"jsonrpc":"2.0","id":41,"method":"resources/read","params":{` + modernMeta + `}}`,
	} {
		_ = tr.Send([]byte(body))
		if got := receiveWithin(t, tr, time.Second); !strings.Contains(got, "-32602") {
			t.Errorf("answer %q", got)
		}
	}
	if rec.count() != 0 {
		t.Errorf("an unsendable request reached the upstream")
	}
}

func TestALegacyVersionThatCannotBeAHeaderIsLeftOut(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, body string) {
		if strings.Contains(body, `"initialize"`) {
			jsonAnswer(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18\r\nX-Injected: 1","capabilities":{},"serverInfo":{"name":"s","version":"1"}}}`)
			return
		}
		jsonAnswer(w, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[]}}`, idOf(body)))
	})
	var logs syncBuffer
	tr, _ := NewHTTP(srv.URL, WithLogs(&logs))
	defer tr.Close()
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`))
	receiveWithin(t, tr, time.Second)
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if got := receiveWithin(t, tr, time.Second); !strings.Contains(got, `"tools"`) {
		t.Errorf("the request was not sent: %q", got)
	}
	if h := rec.last().header; h.Get("MCP-Protocol-Version") != "" || h.Get("X-Injected") != "" {
		t.Errorf("headers %v", h)
	}
	if !strings.Contains(logs.String(), "without MCP protocol headers") {
		t.Errorf("log %q", logs.String())
	}
}

// ADR-0008 §11.5: a 2xx response that does not name the request is delivered
// under the request's id.
func TestA2xxAnswerUnderTheWrongIDIsCorrected(t *testing.T) {
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"no session"}}`,
		`{"jsonrpc":"2.0","result":{"tools":[]}}`,
		`{"jsonrpc":"2.0","id":999,"result":{"tools":[]}}`,
	} {
		var rec recorder
		srv := rec.server(t, func(w http.ResponseWriter, _ string) { jsonAnswer(w, body) })
		tr, _ := NewHTTP(srv.URL)
		_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":71,"method":"tools/list"}`))
		if got := receiveWithin(t, tr, time.Second); !strings.Contains(got, `"id":71`) {
			t.Errorf("%s was delivered as %s", body, got)
		}
		_ = tr.Close()
	}
}

// A stream that answered its request gets no synthesized answer after it,
// whether it then ends or overflows.
func TestAnAnsweredStreamGetsNoExtraAnswer(t *testing.T) {
	answer := `{"jsonrpc":"2.0","id":72,"result":{"tools":[]}}`
	for name, tail := range map[string]string{
		"ends":      "",
		"overflows": "data: " + strings.Repeat("a", maxMessageBytes+1) + "\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			var rec recorder
			srv := rec.server(t, func(w http.ResponseWriter, _ string) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: message\ndata: "+answer+"\n\n"+tail)
			})
			tr, _ := NewHTTP(srv.URL)
			defer tr.Close()
			_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":72,"method":"tools/list"}`))
			if got := receiveWithin(t, tr, 5*time.Second); !strings.Contains(got, `"result"`) {
				t.Fatalf("answer %q", got)
			}
			ch := make(chan []byte, 1)
			go func() {
				if m, ok := tr.Receive(); ok {
					ch <- m
				}
			}()
			select {
			case m := <-ch:
				t.Errorf("a second answer reached the client: %s", m[:min(len(m), 200)])
			case <-time.After(300 * time.Millisecond):
			}
		})
	}
}

// ADR-0008 §11.2: a modern request whose version cannot be a header is not
// sent.
func TestAModernRequestWithAnUnsafeVersionIsNotSent(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, _ string) { w.WriteHeader(500) })
	tr, _ := NewHTTP(srv.URL)
	defer tr.Close()
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":73,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28\r\nX: 1","io.modelcontextprotocol/clientCapabilities":{}}}}`))
	if got := receiveWithin(t, tr, time.Second); !strings.Contains(got, "-32602") {
		t.Errorf("answer %q", got)
	}
	if rec.count() != 0 {
		t.Error("the request reached the upstream")
	}
}

// ADR-0008 §11.7: a version the HTTP client would refuse is left off the
// DELETE, so the session is still ended.
func TestTheDeleteGoesWithoutAnUnsafeVersion(t *testing.T) {
	deleted := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted <- r.Header.Clone()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Mcp-Session-Id", "s1")
		jsonAnswer(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18\r\nX-Injected: 1","capabilities":{},"serverInfo":{"name":"s","version":"1"}}}`)
	}))
	defer srv.Close()

	tr, _ := NewHTTP(srv.URL)
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`))
	receiveWithin(t, tr, time.Second)
	_ = tr.Close()
	select {
	case h := <-deleted:
		if h.Get("MCP-Protocol-Version") != "" || h.Get("X-Injected") != "" {
			t.Errorf("DELETE headers %v", h)
		}
	case <-time.After(time.Second):
		t.Fatal("no DELETE: the session was not ended")
	}
}

// A stream that answered its request under a re-spelled id ("a\u003cb\u0026c" for
// "a<b&c") has answered it: no synthesized answer follows.
func TestAStreamAnsweringUnderAReSpelledIDGetsNoExtraAnswer(t *testing.T) {
	var rec recorder
	srv := rec.server(t, func(w http.ResponseWriter, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"a\\u003cb\\u0026c\",\"result\":{\"tools\":[]}}\n\n")
	})
	tr, _ := NewHTTP(srv.URL)
	defer tr.Close()
	_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":"a<b&c","method":"tools/list"}`))
	if got := receiveWithin(t, tr, 2*time.Second); !strings.Contains(got, `"result"`) {
		t.Fatalf("answer %q", got)
	}
	ch := make(chan []byte, 1)
	go func() {
		if m, ok := tr.Receive(); ok {
			ch <- m
		}
	}()
	select {
	case m := <-ch:
		t.Errorf("a second answer reached the client: %s", m)
	case <-time.After(300 * time.Millisecond):
	}
}

// A synthesized answer and an id correction keep the id's spelling: an
// HTML-escaping encoder would turn "a<b" into "a\u003cb".
func TestSynthesizedAnswersKeepTheIDsSpelling(t *testing.T) {
	for name, answer := range map[string]func(w http.ResponseWriter){
		"synthesized": func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) },
		"corrected":   func(w http.ResponseWriter) { jsonAnswer(w, `{"jsonrpc":"2.0","id":null,"result":{"x":"<&>"}}`) },
		// Through nlink-jp/mcp's Classify (v0.4.0 keeps HTML characters):
		// an error made from a non-JSON body, and an upstream error whose
		// id is rewritten to the request's.
		"classified": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, "<html>bad & worse</html>")
		},
		"rewritten": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"x <y> & z"}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var rec recorder
			srv := rec.server(t, func(w http.ResponseWriter, _ string) { answer(w) })
			tr, _ := NewHTTP(srv.URL)
			defer tr.Close()
			_ = tr.Send([]byte(`{"jsonrpc":"2.0","id":"a<b","method":"tools/list"}`))
			got := receiveWithin(t, tr, time.Second)
			if !strings.Contains(got, `"id":"a<b"`) || strings.Contains(got, `\u003c`) {
				t.Errorf("answer %s", got)
			}
		})
	}
}
