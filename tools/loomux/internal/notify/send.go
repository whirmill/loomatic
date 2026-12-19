package notify

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// post publishes once (ntfy's JSON publishing: POST to the server root); an *Error on any failure.
func post(config Config, m message, env shared.Env) error {
	priority := m.priority
	if priority == 0 {
		priority = config.Priority
	}
	tags := make([]any, len(m.tags))
	for index, tag := range m.tags {
		tags[index] = tag
	}
	payload := jsonvalue.NewObject().Set("topic", config.Topic).Set("title", m.title).Set("message", m.body).
		Set("tags", tags).Set("priority", priority)
	request, err := http.NewRequest(http.MethodPost, config.Server+"/", bytes.NewReader([]byte(jsonvalue.Dump(payload))))
	if err != nil {
		return &Error{fmt.Sprintf("%s unreachable: ValueError", config.host())}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "loomux-notify")
	if secret := token(config, env); secret != "" {
		request.Header.Set("Authorization", "Bearer "+secret)
	}
	client := &http.Client{
		Timeout: time.Duration(sendTimeoutS * float64(time.Second)),
		// urllib follows a POST's 301, 302 and 303 (as a GET) and refuses its 307 and 308 (HTTPError): so does this.
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if via[0].Method == http.MethodPost && next.Response != nil &&
				(next.Response.StatusCode == http.StatusTemporaryRedirect ||
					next.Response.StatusCode == http.StatusPermanentRedirect) {
				return http.ErrUseLastResponse
			}
			if len(via) >= 10 { // urllib's max_redirections
				return http.ErrUseLastResponse
			}
			return nil
		},
		// The proxy from the environment, as urllib's ProxyHandler.
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment},
	}
	answer, err := client.Do(request)
	if err != nil {
		return &Error{fmt.Sprintf("%s unreachable: %s", config.host(), reasonName(err))}
	}
	defer answer.Body.Close()
	if answer.StatusCode < 200 || answer.StatusCode >= 300 {
		return &Error{fmt.Sprintf("%s answered HTTP %d", config.host(), answer.StatusCode)}
	}
	if _, err := io.ReadFull(answer.Body, make([]byte, 4096)); err != nil && !errors.Is(err, io.EOF) &&
		!errors.Is(err, io.ErrUnexpectedEOF) {
		return &Error{fmt.Sprintf("%s unreachable: %s", config.host(), reasonName(err))}
	}
	return nil
}

// reasonName is the Python class of the reason urllib would give for a failed request.
func reasonName(err error) string {
	var dns *net.DNSError
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var timeout interface{ Timeout() bool }
	switch {
	case errors.As(err, &dns):
		return "gaierror"
	case errors.As(err, &unknownAuthority), errors.As(err, &hostname), errors.As(err, &invalid):
		return "SSLCertVerificationError"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "ConnectionRefusedError"
	case errors.Is(err, syscall.ECONNRESET):
		return "ConnectionResetError"
	case errors.Is(err, syscall.ECONNABORTED):
		return "ConnectionAbortedError"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "TimeoutError"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "RemoteDisconnected"
	}
	return "OSError"
}

// logError logs an error once: a line in errors.log only when it differs from the last one logged.
func logError(text string, env shared.Env) {
	directory := stateDir(env)
	if os.MkdirAll(directory, 0o777) != nil {
		return
	}
	last := filepath.Join(directory, "last-error")
	if data, err := os.ReadFile(shared.StateFile(stateDirs(env), "last-error")); err == nil && string(data) == text {
		return
	}
	handle, err := os.OpenFile(filepath.Join(directory, "errors.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
	if err != nil {
		return
	}
	_, err = handle.WriteString(time.Now().Format("2006-01-02T15:04:05-0700") + " " + text + "\n")
	if handle.Close() != nil || err != nil {
		return
	}
	os.WriteFile(last, []byte(text), 0o666)
}

// deliver is the sender's work: compose, post, log a failure once. It never panics.
func deliver(job *jsonvalue.Object, env shared.Env) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logError(panicName(recovered), env)
			code = 1
		}
	}()
	config, err := loadConfig(configPath(env))
	if err == nil {
		if !config.Enabled || len(config.problems()) > 0 {
			return 0
		}
		harness := text(job.Value("harness_label"))
		if harness == "" {
			name := job.Value("harness")
			label, known := harnesses[jsonvalue.Str(name)]
			switch {
			case known:
				harness = label
			case jsonvalue.Truthy(name):
				harness = jsonvalue.Str(name)
			default:
				harness = "?"
			}
		}
		project := text(job.Value("project"))
		if project == "" {
			project = projectOf(text(job.Value("cwd")))
		}
		var where *[2]string
		if pair, ok := job.Value("where").([]any); ok && len(pair) == 2 {
			where = &[2]string{jsonvalue.Str(pair[0]), jsonvalue.Str(pair[1])}
		}
		kind := text(job.Value("kind"))
		if kind == "" {
			kind = "question"
		}
		err = post(config, compose(harness, project, text(job.Value("body")), text(job.Value("block")), kind, where,
			text(job.Value("herdr_pane"))), env)
	}
	if err != nil {
		logError(err.Error(), env)
		return 1
	}
	for _, directory := range stateDirs(env) {
		os.Remove(filepath.Join(directory, "last-error"))
	}
	return 0
}

// panicName stands in for the class name Python logs for an unexpected exception.
func panicName(recovered any) string {
	if err, ok := recovered.(error); ok {
		var runtimeError interface{ RuntimeError() }
		if errors.As(err, &runtimeError) {
			return "RuntimeError"
		}
	}
	return "Exception"
}

// sendJob hands the job to a detached sender (its own session, stdio closed: this binary again as
// `--as=loomux-notify send`) and returns at once; LOOMUX_NOTIFY_SYNC=1 sends in this process instead (tests).
func sendJob(job *jsonvalue.Object, d Deps) {
	env := d.Env
	if env.Get("LOOMUX_NOTIFY_SYNC") == "1" {
		deliver(job, env)
		return
	}
	self := d.Self
	if self == nil {
		executable, err := os.Executable()
		if err != nil {
			logError("cannot start the sender: OSError", env)
			return
		}
		self = []string{executable, "--as=" + Entry}
	}
	command := exec.Command(self[0], append(append([]string{}, self[1:]...), "send")...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if env != nil {
		command.Env = env.Entries()
	}
	// stdout and stderr stay nil (/dev/null); the job goes through a pipe this process writes and closes itself,
	// so it never waits for the sender.
	pipe, err := command.StdinPipe()
	if err == nil {
		err = command.Start()
	}
	if err != nil {
		logError("cannot start the sender: "+osErrorName(err), env)
		return
	}
	pipe.Write([]byte(jsonvalue.Dump(job))) // bounded text: well under a pipe's buffer
	pipe.Close()
	command.Process.Release()
}
