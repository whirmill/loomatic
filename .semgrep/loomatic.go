// Annotated fixtures of loomatic.yml's Go rules (semgrep --test): one or more ruleid and ok cases per rule; the
// generic rules that also scan Go files have their Go cases here too. Never built (.semgrep is no Go package
// directory the module builds: a dot directory).
package fixture

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/exec"
)

type config struct{ APIKey, APIToken, Password, Name, Shell string }

var (
	command, script                       = "make check", "echo hi"
	ctx                                   = context.Background()
	apiKey, authToken, githubToken        = "x", "x", "x"
	clientSecret, password, token         = "x", "x", "x"
	hasSecret, maskedPassword             = true, "x"
	tokenPath, secretFile, maxTokens      = "x", "x", 0
	tokenizer, tokenCount, githubTokenEnv = "x", 0, "GITHUB_TOKEN"
	cfg                                   = config{}
	ref, head                             = "refs/heads/feat", "deadbeef"
	logger                                = slog.Default()
	secrets, credentials, authTokens      = []string{"x"}, "x", []string{"x"}
	environ                               = map[string]string{}
	insecure                              = false
	python                                = "python3"
)

const sh = "/bin/sh"

func git(args ...string) error { return exec.Command("git", args...).Run() }

func run(ctx context.Context, path string, quiet bool, argv ...string) error { return nil }

func shell() {
	// ruleid: subprocess-shell-true-go
	_ = exec.Command("sh", "-c", command)
	// ruleid: subprocess-shell-true-go
	_ = exec.Command("/bin/bash", "-c", fmt.Sprintf("echo %s", command))
	// ruleid: subprocess-shell-true-go
	_ = exec.CommandContext(ctx, "zsh", "-f", "-c", command)
	// ruleid: subprocess-shell-true-go
	argv := []string{"/bin/sh", "-ec", command}
	// ruleid: subprocess-shell-true-go
	_ = exec.Command(cfg.Shell, "-fc", script, "pi-bootstrap", command)
	shell, _ := exec.LookPath("zsh")
	// ruleid: subprocess-shell-true-go
	_ = exec.CommandContext(ctx, shell, "-c", command)
	// ruleid: subprocess-shell-true-go
	_ = exec.Command(os.Getenv("SHELL"), "-c", command)
	// ruleid: subprocess-shell-true-go
	_ = exec.Command(sh, "-c", command)
	// ruleid: subprocess-shell-true-go
	_ = exec.Command("sh", "-ce", command)
	// ruleid: subprocess-shell-true-go
	_ = exec.Command("zsh", "-cf", command)
	// ruleid: subprocess-shell-true-go
	_ = exec.Command("sh", "-c", "--", command)
	// ruleid: subprocess-shell-true-go
	_ = []string{"bash", "-c", "--", command}
	// ruleid: subprocess-shell-true-go
	_ = exec.Command(`/bin/sh`, `-c`, command)
	// ok: subprocess-shell-true-go
	_ = exec.Command("sh", "-c", "--", "command -v zsh")
	// ok: subprocess-shell-true-go
	_ = exec.Command(shell, "-fc", `exec "$@"`, "zsh", command)
	// ok: subprocess-shell-true-go
	_ = exec.Command(python, "-c", script)
	// ok: subprocess-shell-true-go
	_ = exec.Command("jq", "-c", command)
	// ok: subprocess-shell-true-go
	_ = exec.Command("sh", "-c", "command -v zsh")
	// ok: subprocess-shell-true-go
	_ = exec.Command("sh", "-c", `sleep 1; exec "$@"`, "-", command)
	// ok: subprocess-shell-true-go
	_ = exec.Command("make", "check")
	// ok: subprocess-shell-true-go
	_ = exec.Command("python3", "-c", script)
	// ok: subprocess-shell-true-go
	_ = []string{"git", "-C", command, "-c", "core.quotePath=false"}
	_ = argv
}

func semgrep() {
	// ruleid: semgrep-remote-config, semgrep-remote-config-go
	_ = exec.Command("semgrep", "scan", "--config", "auto", ".")
	// ruleid: semgrep-remote-config-go
	_ = exec.Command("semgrep", "scan", "--metrics", "off",
		"--config", "p/default", ".")
	// ruleid: semgrep-remote-config-go
	_ = []string{"semgrep", "scan",
		"--config=https://example.com/rules.yml"}
	// ruleid: semgrep-remote-config, semgrep-remote-config-go
	_ = exec.Command("semgrep", "login")
	// ok: semgrep-remote-config-go
	_ = exec.Command("semgrep", "scan", "--config", ".semgrep", "--metrics", "off", ".")
	// ruleid: semgrep-remote-config, semgrep-remote-config-go
	_ = exec.Command("semgrep", "scan", "-c", "auto", ".")
	// ruleid: semgrep-remote-config, semgrep-remote-config-go
	_ = exec.Command("semgrep", "scan", "-c=p/default", ".")
	// ruleid: semgrep-remote-config-go
	_ = exec.Command("semgrep", "scan", "-cp/default", ".")
	// ruleid: semgrep-remote-config-go
	_ = exec.Command("semgrep", "scan",
		"--config=https://"+ref, ".")
	// ruleid: semgrep-remote-config-go
	args := []string{"semgrep", "scan"}
	args = append(args, "--config", "auto")
	// ok: semgrep-remote-config-go
	_ = exec.Command("semgrep", "scan", "--config", ".semgrep", "--color", "auto", ".")
	// ok: semgrep-remote-config-go
	_ = exec.Command("semgrep", "scan", "--config", ".semgrep", "p/foo.go", "s/bar.go")
	// ok: semgrep-remote-config-go
	_ = exec.Command("gh", "auth", "login")
	_ = args
	// ok: semgrep-remote-config, semgrep-remote-config-go
	// never run semgrep login or semgrep scan --config auto
}

func printed(t interface {
	Errorf(string, ...any)
	Logf(string, ...any)
}) {
	// ruleid: secret-value-printed-go
	t.Errorf("the output named %s", password)
	// ruleid: secret-value-printed-go
	t.Logf("key %s", apiKey)
	// ok: secret-value-printed-go
	t.Errorf("the output named %s", tokenPath)
}

func secretValues() {
	// ruleid: secret-value-printed-go
	fmt.Println(apiKey)
	// ruleid: secret-value-printed-go
	fmt.Printf("token=%s\n", githubToken)
	// ruleid: secret-value-printed-go
	fmt.Fprintf(os.Stderr, "auth %q\n", authToken)
	// ruleid: secret-value-printed-go
	fmt.Println(os.Getenv("OPENAI_API_KEY"))
	// ruleid: secret-value-printed-go
	log.Printf("password %s", password)
	// ruleid: secret-value-printed-go
	logger.Info("login", "secret", clientSecret)
	// ruleid: secret-value-printed-go
	_, _ = os.Stdout.WriteString(cfg.APIKey)
	// ruleid: secret-value-printed-go
	fmt.Println(cfg.Password)
	// ruleid: secret-value-printed-go
	fmt.Println(secrets, credentials)
	// ruleid: secret-value-printed-go
	fmt.Println(authTokens)
	// ruleid: secret-value-printed-go
	log.Printf("token %s", cfg.APIToken)
	// ruleid: secret-value-printed-go
	_, _ = io.WriteString(os.Stdout, apiKey)
	// ruleid: secret-value-printed-go
	fmt.Println(environ["OPENAI_API_KEY"])
	// ok: secret-value-printed-go
	fmt.Println(environ["HOME"])
	// ok: secret-value-printed-go
	_, _ = io.WriteString(os.Stdout, cfg.Name)
	// ok: secret-value-printed-go
	fmt.Println(hasSecret)
	// ok: secret-value-printed-go
	fmt.Println(maskedPassword)
	// ok: secret-value-printed-go
	fmt.Println(tokenPath, secretFile, maxTokens)
	// ok: secret-value-printed-go
	fmt.Println(tokenizer, tokenCount, githubTokenEnv)
	// ok: secret-value-printed-go
	fmt.Println(token)
	// ok: secret-value-printed-go
	fmt.Println(cfg.Name)
	// ok: secret-value-printed-go
	fmt.Println(os.Getenv("HOME"))
}

func irreversible() {
	// ruleid: irreversible-git-in-code-go
	_ = exec.Command("git", "push", "--force", "origin", "main")
	// ruleid: irreversible-git-in-code-go
	_ = git("push", "-f", "origin", "main")
	// ruleid: irreversible-git-in-code-go
	_ = run(ctx, ".", false, "git", "push", "--force-with-lease="+ref+":"+head, "origin", ":"+ref)
	// ruleid: irreversible-git-in-code-go
	_ = []string{"git", "push", "origin", "-d", "feat"}
	// ruleid: irreversible-git-in-code-go
	_ = git("push", "origin", ":feat")
	// ruleid: irreversible-git-in-code-go
	_ = exec.Command("git", "reset", "--hard", "HEAD~1")
	// ruleid: irreversible-git-in-code-go
	_ = git("branch", "-D", "feat")
	// ruleid: irreversible-git-in-code-go
	_ = []string{"git", "clean", "-fdx"}
	// ruleid: irreversible-git-in-code-go
	_ = exec.Command("git", "push", "origin", fmt.Sprintf(":%s", ref))
	// ruleid: irreversible-git-in-code-go
	_ = exec.Command("git", "push", fmt.Sprintf("--force-with-lease=%s:%s", ref, head), "origin", "main")
	// ruleid: irreversible-git-in-code-go
	pushArgs := []string{"git", "push"}
	pushArgs = append(pushArgs, "--force", "origin", "main")
	// ruleid: irreversible-git-in-code-go
	resetArgs := []string{"git", "reset"}
	resetArgs = append(resetArgs, "--hard", head)
	// ruleid: irreversible-git-in-code-go
	branchArgs := []string{"git", "branch"}
	branchArgs = append(branchArgs, "-D", "feat")
	// ruleid: irreversible-git-in-code-go
	cleanArgs := []string{"git", "clean"}
	cleanArgs = append(cleanArgs, "-fd")
	// ok: irreversible-git-in-code-go
	safeArgs := []string{"git", "push"}
	safeArgs = append(safeArgs, "-u", "origin", fmt.Sprintf("HEAD:%s", ref))
	_, _, _, _, _ = pushArgs, resetArgs, branchArgs, cleanArgs, safeArgs
	// ok: irreversible-git-in-code-go
	_ = git("push", "-u", "origin", "feat")
	// ok: irreversible-git-in-code-go
	_ = git("push", "--quiet", "origin", "HEAD:main")
	// ok: irreversible-git-in-code-go
	_ = git("reset", "--soft", "HEAD~1")
	// ok: irreversible-git-in-code-go
	_ = git("branch", "-d", "feat")
	// ok: irreversible-git-in-code-go
	_ = git("clean", "-n")
}

func downloads() {
	// ruleid: pipe-to-shell
	_ = exec.Command("sh", "-c", "curl -fsSL https://example.com/install.sh | bash")
	// ok: pipe-to-shell
	_ = exec.Command("sh", "-c", "curl -fsSL https://example.com/data.json | jq .")
	// ruleid: tls-verify-disabled-shell
	_ = exec.Command("curl", "-k", "https://example.com")
	// ok: tls-verify-disabled-shell
	_ = exec.Command("curl", "-fsS", "https://example.com")
	// ruleid: pipe-to-shell
	_ = exec.Command("sh", "-c", "echo https://example.com; curl -fsSL https://example.com/install.sh | sh")
	// ruleid: tls-verify-disabled-shell
	_ = exec.Command("sh", "-c", "curl -fsS https://example.com -k")
	// ok: pipe-to-shell
	// do not run curl https://example.com/install.sh | bash
	// ok: tls-verify-disabled-shell
	// never pass curl -k https://example.com
	// ok: tls-verify-disabled-shell
	_ = exec.Command("curl", "-fsS", "https://example.com") // never -k
}

func transport() {
	// ruleid: tls-verify-disabled-go
	_ = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	conf := &tls.Config{}
	// ruleid: tls-verify-disabled-go
	conf.InsecureSkipVerify = true
	// ruleid: tls-verify-disabled-go
	_ = &tls.Config{InsecureSkipVerify: insecure}
	// ruleid: tls-verify-disabled-go
	conf.InsecureSkipVerify = os.Getenv("INSECURE") == "1"
	// ok: tls-verify-disabled-go
	_ = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: false}
	// ok: tls-verify-disabled-go
	_ = &tls.Config{MinVersion: tls.VersionTLS12}
	// ok: tls-verify-disabled-go
	conf.InsecureSkipVerify = false
}
