// Package notify is `mux notify` (mux_notify.py): root-session questions to ntfy (docs/notify.md). Off by default;
// the machine-local ${XDG_CONFIG_HOME:-~/.config}/mux/notify.toml switches it on, the token stays in the environment
// or secrets.zsh (read, never run). A harness hook (`mux notify hook HARNESS`) forwards a root's question through a
// detached sender (this binary again, `--as=mux-notify send`), never a lane's.
package notify

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/tools/mux/internal/pyjson"
	"github.com/whirmill/loomatic/tools/mux/internal/shared"
)

const (
	prog            = "mux notify"
	defaultTokenEnv = "NTFY_TOKEN"
	defaultPriority = 4
	sendTimeoutS    = 5.0
	rexTimeoutS     = 3.0
	maxTitle        = 120
	maxBody         = 1200
	maxLine         = 300
)

var (
	topicRule = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	envName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	harnesses = map[string]string{"claude": "Claude Code", "codex": "Codex", "pi": "Pi", "agy": "Antigravity"}
)

// Error is a notify failure said as `mux notify: <message>`.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func configPath(env shared.Env) string {
	base := env.Get("XDG_CONFIG_HOME")
	if base == "" {
		home := env.Get("HOME")
		if home == "" {
			home = shared.Home()
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "mux", "notify.toml")
}

func stateDir(env shared.Env) string { return filepath.Join(shared.StateHome(env), "mux-notify") }

// Config is notify.toml.
type Config struct {
	Enabled  bool
	Server   string
	Topic    string
	TokenEnv string
	Priority int64
}

func defaults() Config { return Config{TokenEnv: defaultTokenEnv, Priority: defaultPriority} }

func (c Config) host() string {
	parts, err := url.Parse(c.Server)
	if err != nil {
		return ""
	}
	return parts.Hostname()
}

func (c Config) problems() []string {
	var found []string
	parts, err := url.Parse(c.Server)
	if err != nil || (parts.Scheme != "http" && parts.Scheme != "https") || parts.Hostname() == "" {
		found = append(found, "server must be an http(s) URL with a host (`mux notify on --server URL`)")
	}
	if !topicRule.MatchString(c.Topic) {
		found = append(found, "topic must be 1-64 letters, digits, - or _ (`mux notify on --topic NAME`)")
	}
	if !envName.MatchString(c.TokenEnv) {
		found = append(found, "token_env must be an environment variable name")
	}
	if c.Priority < 1 || c.Priority > 5 {
		found = append(found, "priority must be 1-5")
	}
	return found
}

// loadConfig is the machine-local config; an absent file is the default (off).
func loadConfig(path string) (Config, error) {
	config := defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return config, nil
	}
	var raw map[string]any
	if err == nil {
		_, err = toml.Decode(string(data), &raw)
		if err != nil {
			return config, &Error{fmt.Sprintf("cannot read %s: TOMLDecodeError", path)}
		}
	} else {
		return config, &Error{fmt.Sprintf("cannot read %s: %s", path, osErrorName(err))}
	}
	wrong := func(key string) error { return &Error{fmt.Sprintf("%s: %s has the wrong type", path, key)} }
	for _, key := range []string{"enabled", "server", "topic", "token_env", "priority"} {
		value, ok := raw[key]
		if !ok {
			continue
		}
		switch key {
		case "enabled":
			flag, ok := value.(bool)
			if !ok {
				return config, wrong(key)
			}
			config.Enabled = flag
		case "priority":
			number, ok := value.(int64)
			if !ok {
				return config, wrong(key)
			}
			config.Priority = number
		default:
			text, ok := value.(string)
			if !ok {
				return config, wrong(key)
			}
			switch key {
			case "server":
				config.Server = text
			case "topic":
				config.Topic = text
			default:
				config.TokenEnv = text
			}
		}
	}
	config.Server = strings.TrimRight(config.Server, "/")
	return config, nil
}

// osErrorName is the Python exception class an OSError would be.
func osErrorName(err error) string {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "PermissionError"
	case errors.Is(err, fs.ErrNotExist):
		return "FileNotFoundError"
	}
	var pathError *fs.PathError
	if errors.As(err, &pathError) && strings.Contains(pathError.Err.Error(), "is a directory") {
		return "IsADirectoryError"
	}
	return "OSError"
}

func saveConfig(config Config, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	enabled := "false"
	if config.Enabled {
		enabled = "true"
	}
	text := "# mux notify (docs/notify.md): machine-local, never committed. The token is not here: token_env names\n" +
		"# the variable ~/.config/zsh/secrets.zsh exports.\n" +
		"enabled = " + enabled + "\n" +
		"server = " + pyjson.Dump(config.Server) + "\n" +
		"topic = " + pyjson.Dump(config.Topic) + "\n" +
		"token_env = " + pyjson.Dump(config.TokenEnv) + "\n" +
		fmt.Sprintf("priority = %d\n", config.Priority)
	return shared.WritePrivate(path, []byte(text), false)
}

func secretsFile(env shared.Env) string {
	home := env.Get("HOME")
	if home == "" {
		home = shared.Home()
	}
	return filepath.Join(home, ".config/zsh/secrets.zsh")
}

// token is the bearer token: the token_env variable, else its literal `export NAME=value` line in secrets.zsh.
func token(config Config, env shared.Env) string {
	if value := env.Get(config.TokenEnv); value != "" {
		return value
	}
	data, err := os.ReadFile(secretsFile(env))
	if err != nil {
		return ""
	}
	line := regexp.MustCompile(`(?m)^[ \t]*export[ \t]+` + regexp.QuoteMeta(config.TokenEnv) + `=(.*)$`)
	found := ""
	for _, match := range line.FindAllStringSubmatch(string(data), -1) {
		raw := strings.TrimSpace(match[1])
		if strings.ContainsAny(raw, "$`") {
			continue
		}
		words, err := shared.Split(raw, true)
		if err == nil && len(words) == 1 && words[0] != "" {
			found = words[0]
		}
	}
	return found
}
