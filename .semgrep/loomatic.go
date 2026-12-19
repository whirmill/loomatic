// Annotated fixtures of loomatic.yml's Go rules (semgrep --test): one or more ruleid and ok cases per rule; the
// generic rules that also scan Go files have their Go cases here too. Never built (.semgrep is no Go package
// directory the module builds: a dot directory).
package fixture

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/exec"
)

type config struct{ APIKey, Password, Name string }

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
)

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
	// ok: semgrep-remote-config-go
	_ = exec.Command("gh", "auth", "login")
}

func secrets() {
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
}

func transport() {
	// ruleid: tls-verify-disabled-go
	_ = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	conf := &tls.Config{}
	// ruleid: tls-verify-disabled-go
	conf.InsecureSkipVerify = true
	// ok: tls-verify-disabled-go
	_ = &tls.Config{MinVersion: tls.VersionTLS12}
	// ok: tls-verify-disabled-go
	conf.InsecureSkipVerify = false
}
