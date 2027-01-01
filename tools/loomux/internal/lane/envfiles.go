package lane

// `lane env-files --machine M` (#411, delivery 2): the transport of `wt-env push` and `wt-env status`, unlisted. On
// the coordinator it reads wt-env's request (internal/envfiles.Request: a push's file bytes, a status's one-time keyed
// digests) from stdin and sends it as the envelope's payload over the forwarding channel: on stdin there too, never a
// word of a command line nor a file. On the target it finds the primary checkout of the request's origin with the
// clone locator and runs envfiles.Serve there; the trailer carries the answer (states and key names only), which the
// coordinator prints as JSON for wt-env. Neither side prints, logs or keeps a value.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/whirmill/loomatic/internal/clones"
	"github.com/whirmill/loomatic/internal/envfiles"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// envRequestMax bounds the request read from stdin (the envelope's own bound is EnvelopeMax).
const envRequestMax = 4 << 20

// EnvFilesMain is `lane env-files [--machine M]`: the request forwarded to M (here), or served (forwarded here).
func EnvFilesMain(machine string) (int, error) {
	if Forwarded != nil {
		if machine != "" {
			return 0, Fail("an env-files forwarded from %s runs on this machine: --machine %s is refused here; nothing "+
				"was done", Forwarded.Machine(), machine)
		}
		return envFilesHere()
	}
	if machine == "" {
		return 0, argError("--machine is required: lane env-files is wt-env push and status's transport")
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, envRequestMax+1))
	if err != nil {
		return 0, Fail("cannot read the wt-env request on stdin: %s; nothing was done", errText(err))
	}
	if len(data) > envRequestMax {
		return 0, Fail("the wt-env request is above the %d-byte bound; nothing was done", envRequestMax)
	}
	value, err := jsonvalue.DecodeString(string(data))
	request, ok := value.(*jsonvalue.Object)
	if err != nil || !ok {
		return 0, Fail("no wt-env request (a JSON object) on stdin; nothing was done")
	}
	op := jsonvalue.Str(request.Value("op"))
	switch op {
	case envfiles.OpPush:
		if _, err := StartRole(nil, "sends .env files to saved machines"); err != nil {
			return 0, err
		}
	case envfiles.OpStatus:
	default:
		return 0, Fail("the wt-env request names no op (push or status); nothing was done")
	}
	target, err := Resolve(machine)
	if err != nil {
		return 0, err
	}
	command := NewCommand("env-files")
	command.Interface = min(ForwardInterface(), EnvFilesInterface) // a caller older than it has none: refused there
	command.Payload = request
	answer, err := Call(target, command, CallOptions{Timeout: ShortS()})
	if err != nil {
		return 0, err
	}
	if err := olderTarget(target, answer, "env-files"); err != nil {
		return 0, err
	}
	result, ok := answer.Trailer.Value("env_files").(*jsonvalue.Object)
	if !ok {
		return 0, FailCode(max(answer.Code, 1), "%s env-files on %s failed (exit %d): %s", Tool, target.Label,
			answer.Code, orDefault(LastError(answer), "no answer"))
	}
	result.Set("machine", target.Label)
	fmt.Fprintln(stdout, jsonvalue.Dump(result))
	return answer.Code, nil
}

// envFilesHere serves the forwarded request: its origin's one primary checkout here, then envfiles.Serve.
func envFilesHere() (int, error) {
	if Forwarded.Payload == nil {
		return 0, Fail("the env-files envelope carries no wt-env request; nothing was done here")
	}
	request := &envfiles.Request{}
	if err := json.Unmarshal([]byte(jsonvalue.Dump(Forwarded.Payload)), request); err != nil {
		return 0, Fail("invalid wt-env request (%s); nothing was done here", errText(err))
	}
	if request.Origin == "" || clones.Normalize(request.Origin) != request.Origin {
		return 0, Fail("the wt-env request names no normalized origin (host/owner/repo); nothing was done here")
	}
	location, err := localClones(request.Origin)
	if err != nil {
		return 0, err
	}
	switch len(location.Paths) {
	case 0:
		return 0, Fail("no clone of %s under %s on %s (%s clone %s --machine %s makes one); nothing was done there",
			request.Origin, location.Root, location.Machine, Tool, request.Origin, location.Machine)
	case 1:
	default:
		return 0, Fail("%d clones of %s on %s: none is the one; nothing was done there", len(location.Paths),
			request.Origin, location.Machine)
	}
	response, err := envfiles.Serve(envGit, location.Path(), os.Getenv("HOME"), request, time.Now())
	if err != nil {
		return 0, Fail("wt-env %s in %s on %s: %s", request.Op, location.Path(), location.Machine, errText(err))
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		return 0, err
	}
	answer, err := jsonvalue.DecodeString(string(encoded))
	if err != nil {
		return 0, err
	}
	if ForwardResult != nil {
		ForwardResult.Set("env_files", answer)
	}
	if request.Op == envfiles.OpPush && response.Held() {
		return 1, nil
	}
	return 0, nil
}

// envGitTimeout bounds each git call of the .env files' listing, here and on a target (as every other git call).
var envGitTimeout = 30 * time.Second

// envGit runs git in dir, bounded by envGitTimeout: its stdout and exit code; err when git could not run or timed out.
func envGit(dir string, args ...string) (string, int, error) {
	code, out, _, err := runText(append([]string{"git", "-C", dir}, args...), envGitTimeout, nil)
	if err != nil {
		return "", 0, err
	}
	return out, code, nil
}
