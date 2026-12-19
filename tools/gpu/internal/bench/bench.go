// Package bench is loomgpu bench (formerly gpu-bench, #334), the port of tools/gpu/lib/bench.py: the profile checks
// against the running instance's OpenAI-compatible endpoint (the tunnel).
//
//	loomgpu bench --url URL --model SERVED --out DIR [--kit KIT] [--profile P] [--runtime R] [--runtime-kind K]
//	              [--instance ID] [--dph PRICE] [--snapshot FILE] [--snapshot-note TEXT] [--prefill FILE...] [--json]
//
// Tests: a short reasoning answer (correctness, first token, tok/s), decode with thinking off, one tool call, and
// prefill of a long prompt, cold then cached. Token counts and speeds come from the server when it reports them
// (llama.cpp timings, the OpenAI usage vLLM returns), else from the client's clock. One JSON report with stable keys is
// saved under DIR and printed (--json) or summarized. It sends no credentials and prints no prompt file contents (only
// name, size and hash). Exit 0 when every test passes, 1 otherwise, 130 when interrupted. KIT (default vast-llm) is
// the launcher named in its messages; VAST_LLM_BENCH_TIMEOUT (seconds per socket operation, default 900) keeps its
// name for every kit.
package bench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

// Schema is the report's schema version.
const Schema = 1

// DefaultKit is the launcher named in messages without --kit.
const DefaultKit = "vast-llm"

const description = "GPU kit bench: the profile checks against the running instance's OpenAI-compatible endpoint " +
	"(the tunnel)."

// The prompts and their expected answers.
const (
	ReasoningPrompt = "A train leaves at 14:35 and arrives at 17:10 on the same day. How many minutes does the trip " +
		"take? Give the final answer as a bare number on the last line."
	ReasoningAnswer = 155
	DecodePrompt    = "In about 250 words of plain prose (no lists, no headings), explain how a lighthouse works."
	ToolPrompt      = "What is the weather in Paris right now? Use the tool."
)

func tool() py.Object {
	return py.NewObject("type", "function", "function", py.NewObject(
		"name", "get_weather", "description", "Current weather for a city.",
		"parameters", py.NewObject("type", "object", "properties", py.NewObject(
			"city", py.NewObject("type", "string"),
			"unit", py.NewObject("type", "string", "enum", []any{"celsius", "fahrenheit"})),
			"required", []any{"city"})))
}

var words = strings.Fields("river stone window market lantern harbor garden engine signal winter copper meadow " +
	"letter bridge forest station ladder candle orbit valley thunder pocket mirror island canvas compass orchard " +
	"tunnel glacier feather anchor circuit desert ribbon falcon marble harvest beacon cellar quarry velvet saddle " +
	"prism kettle meteor walnut trumpet lagoon spiral basket")

// Every test's keys, always present (null when unknown or not reached), so two reports compare key by key.
var (
	streamKeys     = []string{"pass", "error", "wall_s", "ttft_s", "tok_s", "completion_tokens", "prompt_tokens", "content_chars", "reasoning_chars", "finish_reason", "source"}
	prefillRunKeys = []string{"error", "wall_s", "prompt_tokens", "processed_tokens", "cached_tokens", "prompt_ms", "prompt_tok_s", "source"}
)

func blank(keys []string) py.Object {
	object := py.NewObject()
	for _, key := range keys {
		object.Set(key, nil)
	}
	return object
}

func update(object py.Object, pairs ...any) {
	for index := 0; index+1 < len(pairs); index += 2 {
		object.Set(pairs[index].(string), pairs[index+1])
	}
}

func merge(object, other py.Object) {
	for _, key := range other.Keys() {
		value, _ := other.Get(key)
		object.Set(key, value)
	}
}

// caught are the errors a failed request fails its test with (the Python's ERRORS: OSError, ValueError, KeyError,
// http.client.HTTPException).
var caught = []string{"OSError", "ValueError", "KeyError", "HTTPException"}

// guard runs fn; an exception of the caught kinds is returned, another goes on (the Python would crash).
func guard(fn func()) (err *py.Exception) {
	defer func() {
		if recovered := recover(); recovered != nil {
			exception, ok := recovered.(*py.Exception)
			if !ok {
				panic(recovered)
			}
			for _, base := range caught {
				if isA(exception.Kind, base) {
					err = exception
					return
				}
			}
			panic(recovered)
		}
	}()
	fn()
	return nil
}

func isA(kind, base string) bool {
	switch kind {
	case "IncompleteRead", "RemoteDisconnected", "BadStatusLine":
		return base == "HTTPException" || kind == "RemoteDisconnected" && base == "OSError"
	}
	return kit.IsA(kind, base)
}

// httpError is a status the server answered with: urllib's HTTPError, its body kept for the reason.
type httpError struct {
	code int
	body []byte
}

// Endpoint posts JSON to / reads SSE from an OpenAI-compatible server; no Authorization header (loopback tunnel),
// never through a proxy.
type Endpoint struct {
	URL     string
	Timeout time.Duration
	Client  *http.Client
	Now     func() time.Time
	Kit     string
}

// idleConn bounds every read and write by the timeout, as a Python socket timeout bounds each operation.
type idleConn struct {
	net.Conn
	timeout time.Duration
}

func (c *idleConn) Read(b []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
	return c.Conn.Read(b)
}

func (c *idleConn) Write(b []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(c.timeout))
	return c.Conn.Write(b)
}

// NewClient is an HTTP client without a proxy whose every socket operation is bounded by timeout.
func NewClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &idleConn{Conn: conn, timeout: timeout}, nil
		},
		DisableKeepAlives:  true,
		DisableCompression: true,
	}
	return &http.Client{Transport: transport}
}

func (e *Endpoint) clientFor(timeout time.Duration) *http.Client {
	if e.Client != nil {
		return e.Client
	}
	return NewClient(timeout)
}

// raiseRequest raises the Python exception a failed urllib request raises.
func raiseRequest(err error, connected bool) {
	var netError net.Error
	timeout := errors.As(err, &netError) && netError.Timeout()
	var errno syscall.Errno
	switch {
	case timeout && !connected:
		py.Raise("URLError", "timed out")
	case timeout:
		py.Raise("TimeoutError", "timed out")
	case errors.As(err, &errno) && !connected:
		py.Raise("URLError", "[Errno %d] %s", int(errno), common.Strerror(errno))
	case errors.As(err, &errno):
		py.Raise("ConnectionResetError", "[Errno %d] %s", int(errno), common.Strerror(errno))
	case errors.Is(err, io.ErrUnexpectedEOF):
		py.Raise("IncompleteRead", "%s", err)
	case !connected:
		py.Raise("RemoteDisconnected", "Remote end closed connection without response")
	}
	py.Raise("OSError", "%s", err)
}

func (e *Endpoint) open(method, address string, body []byte, timeout time.Duration) *http.Response {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequest(method, address, reader)
	if err != nil {
		py.Raise("URLError", "%s", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "Python-urllib/3")
	response, err := e.clientFor(timeout).Do(request)
	if err != nil {
		raiseRequest(err, false)
	}
	if response.StatusCode >= 400 {
		data, _ := io.ReadAll(response.Body)
		response.Body.Close()
		panic(&httpError{response.StatusCode, data})
	}
	return response
}

func (e *Endpoint) request(path string, body py.Object) *http.Response {
	var data []byte
	if body != nil {
		data = []byte(common.Dumps(body))
	}
	return e.open(http.MethodPost, e.URL+path, data, e.Timeout)
}

// Health checks the server answers on its root (/health, 200) or exits with the launcher's hint.
func (e *Endpoint) Health() error {
	root := strings.TrimSuffix(e.URL, "/v1")
	if !strings.HasSuffix(e.URL, "/v1") {
		root = e.URL
	}
	failure := guardRequest(func() {
		response := e.open(http.MethodGet, root+"/health", nil, 10*time.Second)
		response.Body.Close()
		if response.StatusCode != 200 {
			py.Raise("OSError", "HTTP %d", response.StatusCode)
		}
	}, []string{"OSError"})
	if failure != "" {
		return &exit{1, fmt.Sprintf("[%s] bench: the server does not answer on %s (%s): %s status, %s tunnel", e.Kit,
			root, failure, e.Kit, e.Kit)}
	}
	return nil
}

// guardRequest runs fn and returns the reason of a caught failure ("" when none).
func guardRequest(fn func(), kinds []string) (reason string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if status, ok := recovered.(*httpError); ok {
				reason = reasonHTTP(status)
				return
			}
			exception, ok := recovered.(*py.Exception)
			if !ok {
				panic(recovered)
			}
			for _, base := range kinds {
				if isA(exception.Kind, base) {
					reason = Reason(exception)
					return
				}
			}
			panic(recovered)
		}
	}()
	fn()
	return ""
}

func reasonHTTP(status *httpError) string {
	body := strings.Join(py.Split(py.DecodeReplace(status.body)), " ")
	return fmt.Sprintf("HTTP %d: %s", status.code, py.Slice(body, 0, 200))
}

// Reason is how a failure is reported: an HTTP status with the start of its body, a URL error's reason, or
// "<Kind>: <message>".
func Reason(exception *py.Exception) string {
	if exception.Kind == "URLError" || exception.Kind == "HTTPError" {
		return exception.Message
	}
	return kit.Traceback(exception)
}

func (e *Endpoint) post(body py.Object) (py.Object, float64) {
	start := time.Now()
	response := e.request("/chat/completions", body)
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		raiseRequest(err, true)
	}
	value := loadJSON(data)
	elapsed := time.Since(start).Seconds()
	object, _ := value.(py.Object)
	if object == nil {
		py.Raise("AttributeError", "'%s' object has no attribute 'get'", py.TypeName(value))
	}
	return object, elapsed
}

func loadJSON(data []byte) any {
	if !utf8Valid(data) {
		py.Raise("UnicodeDecodeError", "'utf-8' codec can't decode the response")
	}
	value, err := jsonvalue.Loads(string(data))
	if err != nil {
		py.Raise("JSONDecodeError", "%s", err)
	}
	return value
}

// streamResult is what a streamed completion gave: texts, first-token and end times, the last usage and timings.
type streamResult struct {
	content, reasoning string
	chunks             int
	first              *float64
	usage, timings     any
	finishReason       any
	wall               float64
}

func text(value any) string {
	if !py.Truthy(value) {
		return ""
	}
	s, ok := value.(string)
	if !ok {
		py.Raise("TypeError", "can only concatenate str (not \"%s\") to str", py.TypeName(value))
	}
	return s
}

func (e *Endpoint) stream(body py.Object) streamResult {
	out := streamResult{}
	start := time.Now()
	request := body.Copy()
	request.Set("stream", true)
	request.Set("stream_options", py.NewObject("include_usage", true))
	response := e.request("/chat/completions", request)
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) > 0 {
			line := py.Strip(py.DecodeReplace(raw))
			if strings.HasPrefix(line, "data:") {
				payload := py.Strip(line[5:])
				if payload == "[DONE]" {
					break
				}
				value, decodeErr := jsonvalue.Loads(payload)
				if decodeErr != nil {
					py.Raise("JSONDecodeError", "%s", decodeErr)
				}
				chunk := py.AsObject(value)
				out.usage = py.Or(py.Get(chunk, "usage"), out.usage)
				out.timings = py.Or(py.Get(chunk, "timings"), out.timings)
				for _, choice := range py.OrList(py.Get(chunk, "choices")) {
					delta := py.Or(py.Get(choice, "delta"), py.NewObject())
					content := text(py.Get(delta, "content"))
					thought := text(py.Or(py.Get(delta, "reasoning_content"), py.Get(delta, "reasoning")))
					if (content != "" || thought != "") && out.first == nil {
						first := time.Since(start).Seconds()
						out.first = &first
					}
					if content != "" || thought != "" {
						out.chunks++
					}
					out.content += content
					out.reasoning += thought
					out.finishReason = py.Or(py.Get(choice, "finish_reason"), out.finishReason)
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			raiseRequest(err, true)
		}
	}
	out.wall = time.Since(start).Seconds()
	return out
}

func message(prompt, model string, thinking bool, maxTokens int, extra ...any) py.Object {
	// enable_thinking is the switch of the Qwen, GLM and DeepSeek templates on both llama.cpp (--jinja) and vLLM.
	body := py.NewObject("model", model, "messages", []any{py.NewObject("role", "user", "content", prompt)},
		"max_tokens", maxTokens, "chat_template_kwargs", py.NewObject("enable_thinking", thinking))
	update(body, extra...)
	return body
}

func streamMetrics(result streamResult) py.Object {
	timings := py.Or(result.timings, py.NewObject())
	usage := py.Or(result.usage, py.NewObject())
	metrics := blank(streamKeys)
	update(metrics, "wall_s", py.Round(result.wall, 3), "content_chars", py.RuneLen(result.content),
		"reasoning_chars", py.RuneLen(result.reasoning), "finish_reason", result.finishReason)
	if result.first != nil {
		metrics.Set("ttft_s", py.Round(*result.first, 3))
	}
	if py.Truthy(py.Get(timings, "predicted_n")) {
		update(metrics, "completion_tokens", py.Get(timings, "predicted_n"),
			"tok_s", py.JSONValue(py.RoundAny(py.Or(py.Get(timings, "predicted_per_second"), 0), 2)),
			"prompt_tokens", py.JSONValue(py.Add(py.Or(py.Get(timings, "prompt_n"), 0), py.Or(py.Get(timings, "cache_n"), 0))),
			"source", "server")
		return metrics
	}
	var tokens any = result.chunks
	source := "chunks"
	if py.Truthy(py.Get(usage, "completion_tokens")) {
		tokens, source = py.Get(usage, "completion_tokens"), "usage"
	}
	update(metrics, "completion_tokens", tokens, "prompt_tokens", py.Get(usage, "prompt_tokens"), "source", source)
	first := 0.0
	if result.first != nil {
		first = *result.first
	}
	decode := result.wall - first
	if py.Truthy(tokens) && decode > 0 {
		metrics.Set("tok_s", py.Round(py.Float(tokens)/decode, 2))
	}
	return metrics
}

var numbers = py.Pattern(`-?\d+`)

// LastNumber is the last integer in text (commas ignored), or nil.
func LastNumber(text string) any {
	found := numbers.FindAllString(strings.ReplaceAll(text, ",", ""), -1)
	if len(found) == 0 {
		return nil
	}
	return py.Number(py.IntBig(found[len(found)-1]).String())
}

func testReasoning(api *Endpoint, model string) py.Object {
	test := blank(streamKeys)
	update(test, "answer", nil, "answer_ok", false)
	if err := guard(func() {
		result := api.streamGuarded(message(ReasoningPrompt, model, true, 4096))
		merge(test, streamMetrics(result))
		answer := LastNumber(result.content)
		test.Set("answer", answer)
		ok := answer != nil && py.Eq(answer, ReasoningAnswer)
		test.Set("answer_ok", ok)
		test.Set("pass", ok)
	}); err != nil {
		update(test, "error", Reason(err), "answer_ok", false)
	}
	test.Set("pass", py.Truthy(py.Get(test, "pass")))
	return test
}

func testDecode(api *Endpoint, model string) py.Object {
	test := blank(streamKeys)
	test.Set("thinking_off", nil)
	if err := guard(func() {
		merge(test, streamMetrics(api.streamGuarded(message(DecodePrompt, model, false, 512))))
		thinkingOff := py.Eq(py.Get(test, "reasoning_chars"), 0)
		test.Set("thinking_off", thinkingOff)
		test.Set("pass", thinkingOff && py.Truthy(py.Get(test, "content_chars")) &&
			!py.Less(py.Or(py.Get(test, "completion_tokens"), 0), 32))
	}); err != nil {
		test.Set("error", Reason(err))
	}
	test.Set("pass", py.Truthy(py.Get(test, "pass")))
	return test
}

func testToolCall(api *Endpoint, model string) py.Object {
	test := py.NewObject("pass", false, "error", nil, "wall_s", nil, "name", nil, "arguments", nil, "finish_reason", nil)
	if err := guard(func() {
		body, wall := api.postGuarded(message(ToolPrompt, model, false, 1024, "tools", []any{tool()}, "tool_choice", "auto"))
		choice := py.Index(py.Or(py.Get(body, "choices"), []any{py.NewObject()}), 0)
		calls := py.OrList(py.Get(py.Or(py.Get(choice, "message"), py.NewObject()), "tool_calls"))
		update(test, "wall_s", py.Round(wall, 3), "finish_reason", py.Get(choice, "finish_reason"))
		if len(calls) > 0 {
			function := py.Or(py.Get(calls[0], "function"), py.NewObject())
			test.Set("name", py.Get(function, "name"))
			arguments := py.Or(py.Get(function, "arguments"), "{}")
			text, ok := arguments.(string)
			if !ok {
				py.Raise("TypeError", "the JSON object must be str, bytes or bytearray, not %s", py.TypeName(arguments))
			}
			if value, err := jsonvalue.Loads(text); err == nil {
				test.Set("arguments", value)
			} else {
				test.Set("arguments", py.Get(function, "arguments"))
			}
		}
		city := any("")
		if arguments, ok := py.Get(test, "arguments").(py.Object); ok {
			city = py.GetOr(arguments, "city", "")
		}
		test.Set("pass", py.Eq(py.Get(test, "name"), "get_weather") && strings.Contains(strings.ToLower(py.Str(city)), "paris"))
	}); err != nil {
		test.Set("error", Reason(err))
	}
	return test
}

// SyntheticText is the deterministic filler (~13k tokens): the same text every run, so runs compare.
func SyntheticText(count int) string {
	rng := py.NewRandom(160)
	var sentences []string
	for count > 0 {
		n := int(rng.RandInt(8, 18))
		chosen := make([]string, n)
		for index := range chosen {
			chosen[index] = words[rng.Choice(len(words))]
		}
		sentences = append(sentences, py.Capitalize(strings.Join(chosen, " "))+".")
		count -= n
	}
	return strings.Join(sentences, " ")
}

func prefillRun(api *Endpoint, model, prompt string) py.Object {
	run := blank(prefillRunKeys)
	var body py.Object
	var wall float64
	if err := guard(func() { body, wall = api.postGuarded(message(prompt, model, false, 8)) }); err != nil {
		run.Set("error", Reason(err))
		return run
	}
	timings := py.Or(py.Get(body, "timings"), py.NewObject())
	usage := py.Or(py.Get(body, "usage"), py.NewObject())
	run.Set("wall_s", py.Round(wall, 3))
	if py.Get(timings, "prompt_n") != nil { // llama.cpp: prompt_n tokens processed now, cache_n reused
		promptN := py.Get(timings, "prompt_n")
		update(run, "processed_tokens", promptN, "cached_tokens", py.Or(py.Get(timings, "cache_n"), 0),
			"prompt_tokens", py.JSONValue(py.Add(promptN, py.Or(py.Get(timings, "cache_n"), 0))),
			"prompt_ms", py.JSONValue(py.RoundAny(py.Or(py.Get(timings, "prompt_ms"), 0), 1)),
			"prompt_tok_s", py.JSONValue(py.RoundAny(py.Or(py.Get(timings, "prompt_per_second"), 0), 1)), "source", "server")
		return run
	}
	cached := py.Get(py.Or(py.Get(usage, "prompt_tokens_details"), py.NewObject()), "cached_tokens")
	source := "client"
	if py.Truthy(usage) {
		source = "usage"
	}
	update(run, "prompt_tokens", py.Get(usage, "prompt_tokens"), "cached_tokens", cached, "source", source)
	if py.Get(usage, "prompt_tokens") != nil && cached != nil {
		run.Set("processed_tokens", py.JSONValue(py.Sub(py.Get(usage, "prompt_tokens"), cached)))
	}
	if py.Truthy(py.Get(usage, "prompt_tokens")) && wall > 0 { // a one-token answer: wall time is about the prefill
		run.Set("prompt_tok_s", py.Round(py.Float(py.Get(usage, "prompt_tokens"))/wall, 1))
	}
	return run
}

func testPrefill(api *Endpoint, model, label, text, nonce string) py.Object {
	data := []byte(text)
	sum := sha256.Sum256(data)
	test := py.NewObject("pass", false, "source", label, "bytes", len(data), "sha256", hex.EncodeToString(sum[:])[:16],
		"cold", nil, "cached", nil, "speedup", nil, "cache_hit", nil)
	// The nonce first: a prompt prefilled by an earlier bench is cold again; the second call repeats it exactly.
	prompt := "Bench run " + nonce + ". Read the text, then reply with the single word OK.\n\n" + text + "\n\nReply with OK."
	cold := prefillRun(api, model, prompt)
	test.Set("cold", cold)
	if py.Get(cold, "error") == nil {
		test.Set("cached", prefillRun(api, model, prompt))
	}
	cached := py.Or(py.Get(test, "cached"), py.NewObject())
	if py.Truthy(py.Get(cold, "wall_s")) && py.Truthy(py.Get(cached, "wall_s")) {
		speedup := py.Round(py.Float(py.Get(cold, "wall_s"))/py.Float(py.Get(cached, "wall_s")), 2)
		test.Set("speedup", speedup)
		known := py.Get(cached, "cached_tokens")
		hit := speedup >= 1.5
		if known != nil {
			hit = py.Truthy(known)
		}
		test.Set("cache_hit", hit)
		test.Set("pass", hit && !py.Eq(py.Get(cold, "prompt_tokens"), 0))
	}
	return test
}

// postGuarded and streamGuarded turn an HTTP error status into the caught HTTPError the Python's handlers saw.
func (e *Endpoint) postGuarded(body py.Object) (result py.Object, wall float64) {
	defer rethrowHTTP()
	return e.post(body)
}

func (e *Endpoint) streamGuarded(body py.Object) streamResult {
	defer rethrowHTTP()
	return e.stream(body)
}

func rethrowHTTP() {
	if recovered := recover(); recovered != nil {
		if status, ok := recovered.(*httpError); ok {
			panic(&py.Exception{Kind: "HTTPError", Message: reasonHTTP(status)})
		}
		panic(recovered)
	}
}

var memTotal = py.Pattern(`MemTotal:\s+(\d+)\s*kB`)

// ParseSnapshot reads the launcher's server snapshot: nvidia-smi CSV (index, name, memory used/total MiB, PCIe gen
// and width current/max), then the --- cpu.max, --- memory.max and --- meminfo sections; nil when it says nothing.
func ParseSnapshot(text string) py.Object {
	sections := map[string][]string{"gpus": nil}
	current := "gpus"
	for _, line := range py.SplitLines(text) {
		if strings.HasPrefix(line, "--- ") {
			current = py.Strip(line[4:])
			sections[current] = []string{}
		} else if py.Strip(line) != "" {
			sections[current] = append(sections[current], py.Strip(line))
		}
	}
	gpus := []any{}
	number := func(value string) any {
		if py.IsDigits(value) {
			return py.Number(py.IntBig(value).String())
		}
		return nil // "[N/A]" stays null
	}
	for _, line := range sections["gpus"] {
		var cells []string
		for _, cell := range strings.Split(line, ",") {
			cells = append(cells, py.Strip(cell))
		}
		if len(cells) != 8 || !py.IsDigits(cells[0]) {
			continue
		}
		gpus = append(gpus, py.NewObject("index", py.Number(py.IntBig(cells[0]).String()), "name", cells[1],
			"memory_used_mib", number(cells[2]), "memory_total_mib", number(cells[3]), "pcie_gen", number(cells[4]),
			"pcie_gen_max", number(cells[5]), "pcie_width", number(cells[6]), "pcie_width_max", number(cells[7])))
	}
	var quota any
	cpuLine := ""
	if lines := sections["cpu.max"]; len(lines) > 0 {
		cpuLine = lines[0]
	}
	if cpu := py.Split(cpuLine); len(cpu) == 2 && py.IsDigits(cpu[0]) && py.IsDigits(cpu[1]) && py.IntBig(cpu[1]).Sign() != 0 {
		quota = py.Round(bigRatio(py.IntBig(cpu[0]), py.IntBig(cpu[1])), 2)
	}
	limit := ""
	if lines := sections["memory.max"]; len(lines) > 0 {
		limit = lines[0]
	}
	var memoryLimit, hostMemory any
	if py.IsDigits(limit) {
		memoryLimit = py.Round(bigRatio(py.IntBig(limit), big.NewInt(1e9)), 1)
	}
	if match := memTotal.FindStringSubmatch(strings.Join(sections["meminfo"], " ")); match != nil {
		hostMemory = py.Round(bigRatio(new(big.Int).Mul(py.IntBig(match[1]), big.NewInt(1024)), big.NewInt(1e9)), 1)
	}
	if len(gpus) == 0 && !py.Truthy(quota) && !py.Truthy(memoryLimit) && !py.Truthy(hostMemory) {
		return nil
	}
	return py.NewObject("gpus", gpus, "cpu_quota_cores", quota, "memory_limit_gb", memoryLimit, "host_memory_gb", hostMemory)
}

// bigRatio is int / int as Python's true division (correctly rounded).
func bigRatio(a, b *big.Int) float64 {
	value, _ := new(big.Rat).SetFrac(a, b).Float64()
	return value
}

// Save writes the report as <out>/<UTC stamp>[-n].json (mode 600, its directory 700) and returns its path.
func Save(report py.Object, out string, now time.Time) (string, error) {
	if err := os.MkdirAll(out, 0o777); err != nil {
		return "", err
	}
	if err := os.Chmod(out, 0o700); err != nil {
		return "", err
	}
	stamp := now.UTC().Format("20060102T150405Z")
	path := filepath.Join(out, stamp+".json")
	for n := 1; common.Exists(path) || common.IsSymlink(path); {
		n++
		path = filepath.Join(out, fmt.Sprintf("%s-%d.json", stamp, n))
	}
	handle, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = handle.WriteString(common.DumpsWith(report, jsonout.Options{Indent: 2}) + "\n")
	if closeErr := closeFile(handle); err == nil { // the with block's close raises too
		err = closeErr
	}
	return path, err
}

// closeFile closes a saved report (a variable for tests).
var closeFile = (*os.File).Close

func format(value any, spec, unit string) string {
	if value == nil {
		return "?"
	}
	return py.Format(value, spec) + unit
}

// Summary is the report's terminal summary.
func Summary(report py.Object, path, kitName string) string {
	tests := py.Item(report, "tests")
	mark := func(test any) string {
		if py.Truthy(py.Item(test, "pass")) {
			return "PASS"
		}
		return "FAIL"
	}
	errorText := func(test any) string {
		if value := py.Item(test, "error"); py.Truthy(value) {
			return "  error: " + py.Str(value)
		}
		return ""
	}
	r, d, c := py.Item(tests, "reasoning"), py.Item(tests, "decode"), py.Item(tests, "tool_call")
	lines := []string{
		fmt.Sprintf("[%s] bench %s (%s, %s) on %s", kitName, py.Str(py.Item(report, "profile")),
			py.Str(py.Item(report, "model")), py.Str(py.Item(report, "runtime")), py.Str(py.Item(report, "endpoint"))),
		fmt.Sprintf("reasoning  %s  answer %s (expected %d), first token %s, %s tok/s (%s)", mark(r),
			format(py.Item(r, "answer"), "", ""), ReasoningAnswer, format(py.Item(r, "ttft_s"), ".2f", " s"),
			format(py.Item(r, "tok_s"), ".1f", ""), py.Str(py.Item(r, "source"))) + errorText(r),
		fmt.Sprintf("decode     %s  %s tokens, %s tok/s, thinking off: %s", mark(d),
			format(py.Item(d, "completion_tokens"), "", ""), format(py.Item(d, "tok_s"), ".1f", ""),
			format(py.Item(d, "thinking_off"), "", "")) + errorText(d),
		fmt.Sprintf("tool_call  %s  %s %s in %s", mark(c), format(py.Item(c, "name"), "", ""),
			common.Dumps(py.Item(c, "arguments")), format(py.Item(c, "wall_s"), ".2f", " s")) + errorText(c),
	}
	for _, p := range py.List(py.Item(tests, "prefill")) {
		cold := py.Or(py.Item(p, "cold"), py.NewObject())
		cached := py.Or(py.Item(p, "cached"), py.NewObject())
		line := fmt.Sprintf("prefill    %s  %s: %s tok, cold %s (%s tok/s), cached %s (reused %s tok, x%s)", mark(p),
			py.Str(py.Item(p, "source")), format(py.Get(cold, "prompt_tokens"), "", ""),
			format(py.Get(cold, "wall_s"), ".1f", " s"), format(py.Get(cold, "prompt_tok_s"), ".0f", ""),
			format(py.Get(cached, "wall_s"), ".1f", " s"), format(py.Get(cached, "cached_tokens"), "", ""),
			format(py.Item(p, "speedup"), "", ""))
		if py.Truthy(py.Get(cold, "error")) || py.Truthy(py.Get(cached, "error")) {
			line += "  error: " + py.Str(py.Or(py.Item(cold, "error"), py.Get(cached, "error")))
		}
		lines = append(lines, line)
	}
	if server := py.Item(report, "server"); py.Truthy(server) {
		var used, total float64
		links := map[string]bool{}
		gpus := py.List(py.Item(server, "gpus"))
		for _, g := range gpus {
			used += py.Float(py.Or(py.Item(g, "memory_used_mib"), 0))
			total += py.Float(py.Or(py.Item(g, "memory_total_mib"), 0))
			links[fmt.Sprintf("gen%s/%s x%s/%s", py.Str(py.Item(g, "pcie_gen")), py.Str(py.Item(g, "pcie_gen_max")),
				py.Str(py.Item(g, "pcie_width")), py.Str(py.Item(g, "pcie_width_max")))] = true
		}
		var sorted []string
		for link := range links {
			sorted = append(sorted, link)
		}
		sort.Strings(sorted)
		linkText := strings.Join(sorted, ", ")
		if linkText == "" {
			linkText = "?"
		}
		lines = append(lines, fmt.Sprintf("server     %d GPU, VRAM %s/%s GiB, PCIe %s, CPU quota %s, RAM limit %s (host %s)",
			len(gpus), py.Format(used/1024, ".1f"), py.Format(total/1024, ".1f"), linkText,
			format(py.Item(server, "cpu_quota_cores"), "", ""), format(py.Item(server, "memory_limit_gb"), "", " GB"),
			format(py.Item(server, "host_memory_gb"), "", " GB")))
	} else {
		note := py.Item(report, "server_note")
		if !py.Truthy(note) {
			note = "no snapshot"
		}
		lines = append(lines, "server     not collected: "+py.Str(note))
	}
	verdict := "some tests failed"
	if py.Truthy(py.Item(report, "pass")) {
		verdict = "all tests passed"
	}
	lines = append(lines, verdict+"; report: "+path)
	return strings.Join(lines, "\n")
}

// exit is a SystemExit: its message printed on stderr, then the code.
type exit struct {
	code    int
	message string
}

func (e *exit) Error() string { return e.message }

// earlyKit reads --kit as the Python's early parser did (parse_known_args with --kit nargs="?" const vast-llm): the
// launcher names the usage too, so it is read before the parser that prints it.
func earlyKit(argv []string) string {
	named := DefaultKit
	for index := 0; index < len(argv); index++ {
		arg := argv[index]
		if arg == "--" {
			break
		}
		name, value, hasValue := strings.Cut(arg, "=")
		if len(name) < 3 || !strings.HasPrefix(name, "--") || !strings.HasPrefix("--kit", name) {
			continue
		}
		switch {
		case hasValue:
			named = value
		case index+1 < len(argv) && isValue(argv[index+1]):
			named = argv[index+1]
			index++
		default:
			named = DefaultKit
		}
	}
	return named
}

var negativeNumber = regexp.MustCompile(`^-\.?\d`)

// isValue is argparse's reading of an argument as a value ('A') in the early parser (it knows only --kit): anything
// not starting with "-", "-" itself, a negative number, or a string with a space.
func isValue(arg string) bool {
	return arg == "" || arg[0] != '-' || arg == "-" || negativeNumber.MatchString(arg) || strings.Contains(arg, " ")
}

// Args are the parsed command line.
type Args struct {
	Kit, URL, Model, Out                         string
	Profile, Runtime, RuntimeKind, Instance, DPH string
	Snapshot, SnapshotNote                       string
	Prefill                                      []string
	JSON                                         bool
	parser                                       *cli.Parser
}

func parse(argv []string, stdout, stderr io.Writer) (*Args, int, bool) {
	named := earlyKit(argv)
	a := &Args{Kit: DefaultKit}
	p := cli.New(named+" bench", description)
	p.Stdout, p.Stderr = stdout, stderr
	p.String(&a.Kit, "the launcher running the bench, named in messages (vast-llm)", "--kit")
	p.String(&a.URL, "", "--url").Required()
	p.String(&a.Model, "", "--model").Required()
	p.String(&a.Out, "", "--out").Required()
	p.String(&a.Profile, "", "--profile")
	p.String(&a.Runtime, "", "--runtime")
	p.String(&a.RuntimeKind, "", "--runtime-kind")
	p.String(&a.Instance, "", "--instance")
	p.String(&a.DPH, "", "--dph")
	p.String(&a.Snapshot, "", "--snapshot")
	p.String(&a.SnapshotNote, "", "--snapshot-note")
	p.Extend(&a.Prefill, "long prompts to prefill, cold then cached (default: a built-in ~13k-token text)", "--prefill").
		Metavar("FILE")
	p.Flag(&a.JSON, "print the whole JSON report instead of a summary", "--json")
	a.parser = p
	code, ok := p.Run(argv)
	return a, code, ok
}

var dphPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// Main runs loomgpu bench (formerly gpu-bench) with argv (without the program name): its exit code.
func Main(argv []string, deps kit.Deps) int {
	deps = deps.Fill()
	return kit.Run(deps.Stderr, nil, func() int { return run(argv, deps) })
}

func readText(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return py.UniversalNewlines(py.DecodeReplace(data)), nil
}

func strerror(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return common.Strerror(errno)
	}
	return common.OSErrorText(err)
}

func run(argv []string, deps kit.Deps) int {
	environ := deps.Env()
	timeoutText := environ["VAST_LLM_BENCH_TIMEOUT"]
	timeout := 900.0
	if timeoutText != "" {
		timeout = py.ParseFloat(timeoutText) // seconds per request: cold 128k prefills are slow
	}
	args, code, ok := parse(argv, deps.Stdout, deps.Stderr)
	if !ok {
		return code
	}
	kitName := args.Kit
	type source struct{ label, text string }
	var sources []source
	for _, name := range args.Prefill {
		text, err := readText(name)
		if err != nil {
			args.parser.PrintError(fmt.Sprintf("--prefill %s: %s", name, strerror(err)))
			return cli.ExitUsage
		}
		sources = append(sources, source{filepath.Base(name), text})
	}
	if len(sources) == 0 {
		sources = []source{{"synthetic", SyntheticText(10_000)}}
	}
	api := &Endpoint{URL: strings.TrimRight(args.URL, "/"), Timeout: time.Duration(timeout * float64(time.Second)),
		Kit: kitName}
	if deps.Client != nil && deps.Client.Transport != nil {
		api.Client = deps.Client
	}
	if err := api.Health(); err != nil {
		fmt.Fprintln(deps.Stderr, err.Error())
		return 1
	}
	snapshotText := ""
	if args.Snapshot != "" {
		snapshotText, _ = readText(args.Snapshot)
	}
	server := ParseSnapshot(snapshotText)
	var note any
	if server == nil {
		note = args.SnapshotNote
		if args.SnapshotNote == "" {
			note = "the instance printed no GPU or cgroup facts"
		}
	}
	started := deps.Now()
	clock := time.Now()
	nonce := strconv.FormatInt(started.UnixNano(), 16)
	tests := py.NewObject("reasoning", testReasoning(api, args.Model), "decode", testDecode(api, args.Model),
		"tool_call", testToolCall(api, args.Model))
	prefills := []any{}
	for _, item := range sources {
		prefills = append(prefills, testPrefill(api, args.Model, item.label, item.text, nonce))
	}
	tests.Set("prefill", prefills)
	orNone := func(text string) any {
		if text == "" {
			return nil
		}
		return text
	}
	var dph any
	if dphPattern.MatchString(args.DPH) {
		dph = py.ParseFloat(args.DPH)
	}
	pass := true
	for _, key := range []string{"reasoning", "decode", "tool_call"} {
		pass = pass && py.Truthy(py.Item(py.Item(tests, key), "pass"))
	}
	for _, p := range prefills {
		pass = pass && py.Truthy(py.Item(p, "pass"))
	}
	var serverValue any
	if server != nil {
		serverValue = server
	}
	report := py.NewObject("schema", Schema, "profile", orNone(args.Profile), "model", args.Model,
		"runtime", orNone(args.Runtime), "runtime_kind", orNone(args.RuntimeKind), "endpoint", args.URL,
		"instance", orNone(args.Instance), "dph_total", dph, "started_at", isoSeconds(started),
		"finished_at", isoSeconds(deps.Now()), "duration_s", py.Round(time.Since(clock).Seconds(), 1), "pass", pass,
		"tests", tests, "server", serverValue, "server_note", note)
	path, err := Save(report, args.Out, deps.Now())
	if err != nil {
		common.OSError(err)
	}
	if args.JSON {
		fmt.Fprintln(deps.Stdout, common.DumpsWith(report, jsonout.Options{Indent: 2}))
		fmt.Fprintf(deps.Stderr, "[%s] report: %s\n", kitName, path)
	} else {
		fmt.Fprintln(deps.Stdout, Summary(report, path, kitName))
	}
	if pass {
		return 0
	}
	return 1
}

// isoSeconds is datetime.now(timezone.utc).isoformat(timespec="seconds").
func isoSeconds(now time.Time) string { return now.UTC().Format("2006-01-02T15:04:05+00:00") }

func utf8Valid(data []byte) bool { return py.DecodeReplace(data) == string(data) }
