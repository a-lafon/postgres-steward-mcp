package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/a-lafon/postgres-steward-mcp/skills"
)

// client is an AI client that setup configures through its own command line.
type client struct {
	name, label string // name is also its command, and ~/.<name> its configuration directory
	// homeEnv is the environment variable that moves that directory; skills is then the directory of the skills in it.
	homeEnv, skills string
	// register adds or replaces the server entry name, which runs command with env.
	register func(ctx context.Context, getenv func(string) string, name string, env map[string]string, command []string) error
}

var clients = []*client{
	{"claude", "Claude Code", "CLAUDE_CONFIG_DIR", "skills", registerClaude},
	{"codex", "Codex", "CODEX_HOME", "skills", registerCodex},
	{"copilot", "Copilot CLI", "COPILOT_HOME", "skills", registerCopilot},
	{"gemini", "Gemini CLI", "GEMINI_CLI_HOME", ".gemini/skills", registerGemini}, // the variable replaces ~
}

func clientNames() string {
	var names []string
	for _, c := range clients {
		names = append(names, c.name)
	}
	return strings.Join(names, ", ")
}

func (c *client) installed() bool {
	_, err := exec.LookPath(c.name)
	return err == nil
}

// clientPath returns a path of the configuration of a client: moved in the directory that the variable homeEnv names,
// or usual in the home directory. It returns "" with the error when there is none.
func clientPath(getenv func(string) string, homeEnv, moved, usual string) (string, error) {
	if dir := getenv(homeEnv); dir != "" {
		return filepath.Join(dir, moved), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, usual), nil
}

// uriPassword is the user of a URI, then its password.
var uriPassword = regexp.MustCompile(`(://[^:/@\s]*):[^/@\s]*@`)

// register adds the server entry to c, or replaces it so that running setup again updates it.
func (s *session) register(ctx context.Context, c *client, env map[string]string, command []string) error {
	if err := c.register(ctx, s.getenv, s.opts.name, env, command); err != nil {
		// The output of the client may repeat a URI, as given or written in JSON: show none with its password.
		return fmt.Errorf("%s: %s", c.label, uriPassword.ReplaceAllString(err.Error(), "$1@"))
	}
	s.say("✓", "%s: server %q registered (%s)", c.label, s.opts.name, strings.Join(command, " "))
	return nil
}

// registerCodex relies on codex mcp add, which replaces an entry of the same name.
func registerCodex(ctx context.Context, _ func(string) string, name string, env map[string]string, command []string) error {
	return runCLI(ctx, "codex", addArgs(name, env, command)...)
}

// addArgs returns the arguments of mcp add for codex and copilot, which take the same ones.
func addArgs(name string, env map[string]string, command []string) []string {
	args := []string{"mcp", "add", name}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		args = append(args, "--env", k+"="+env[k])
	}
	return append(append(args, "--"), command...)
}

// registerCopilot replaces the entry in the user configuration the way registerClaude does, since copilot mcp add
// refuses an existing name too. The previous entry is added back from its command, arguments and environment.
func registerCopilot(ctx context.Context, getenv func(string) string, name string, env map[string]string, command []string) error {
	config, err := clientPath(getenv, "COPILOT_HOME", "mcp-config.json", ".copilot/mcp-config.json")
	if err != nil {
		return err
	}
	return replaceEntry(config, name,
		func() error { return runCLI(ctx, "copilot", "mcp", "remove", name) },
		func() error { return runCLI(ctx, "copilot", addArgs(name, env, command)...) },
		func(old json.RawMessage) error {
			// shortcut: drops the tools and timeout of the old entry; enough as long as setup writes neither.
			var e server
			if err := json.Unmarshal(old, &e); err != nil || e.Command == "" {
				return errors.New("it is not a local server")
			}
			return runCLI(ctx, "copilot", addArgs(name, e.Env, append([]string{e.Command}, e.Args...))...)
		})
}

// registerGemini relies on gemini mcp add, which replaces an entry of the same name, in the user scope rather than
// the project one it defaults to. --env=K=V keeps the array flag from taking the name, and -- keeps the server's
// arguments from being read as gemini's.
func registerGemini(ctx context.Context, _ func(string) string, name string, env map[string]string, command []string) error {
	args := []string{"mcp", "add", "-s", "user"}
	var uri []string
	for _, k := range slices.Sorted(maps.Keys(env)) {
		// gemini mcp add keeps a value up to its first "=" only (0.71.1): a URI with a query would be cut. The server
		// also reads the URI as its argument, which gemini stores intact; not with a password, which an argument would
		// show to every local user in the process list.
		if strings.Contains(env[k], "=") {
			if u, err := url.Parse(env[k]); k == "DATABASE_URI" && err == nil { // Password is false on a URI without a user
				if _, ok := u.User.Password(); !ok {
					uri = []string{env[k]}
					continue
				}
			}
			return fmt.Errorf("gemini mcp add cuts the value of %s at its first \"=\"; run setup with --print and add the entry to ~/.gemini/settings.json by hand", k)
		}
		args = append(args, "--env="+k+"="+env[k])
	}
	args = append(append(args, name, command[0], "--"), command[1:]...)
	return runCLI(ctx, "gemini", append(args, uri...)...)
}

// registerClaude replaces the entry in the user scope. claude mcp add refuses an existing name, so the old entry is
// removed first; it is read beforehand and added back if the new one is refused, so that a failed run never leaves
// the user without a server. The entry is an argument: claude refuses to read it from standard input inside a Claude
// Code session, where an agent may run setup. Only --inline puts a password in it, as codex's --env does anyway.
func registerClaude(ctx context.Context, getenv func(string) string, name string, env map[string]string, command []string) error {
	add := func(entry json.RawMessage) error {
		return runCLI(ctx, "claude", "mcp", "add-json", "-s", "user", name, string(entry))
	}
	// Strings always marshal, and without a home directory there is no entry to replace.
	entry, _ := json.Marshal(map[string]any{"type": "stdio", "command": command[0], "args": command[1:], "env": env})
	config, _ := clientPath(getenv, "CLAUDE_CONFIG_DIR", ".claude.json", ".claude.json")
	return replaceEntry(config, name,
		func() error { return runCLI(ctx, "claude", "mcp", "remove", "-s", "user", name) },
		func() error { return add(entry) }, add)
}

// replaceEntry removes the entry name when the configuration file config holds one, and adds the new one; if the add
// fails it adds the old one back, so that a failed run never leaves the user without a server. Ctrl-C waits for the
// end of this function, so that it cannot fall between the removal and the add.
func replaceEntry(config, name string, remove, add func() error, addOld func(json.RawMessage) error) error {
	critical.Lock()
	defer critical.Unlock()
	old := configEntry(config, name)
	if old != nil {
		if err := remove(); err != nil {
			return err
		}
	}
	addErr := add()
	if addErr == nil || old == nil {
		return addErr
	}
	if err := addOld(old); err != nil {
		return fmt.Errorf("%w\nthe previous entry %q was removed and could not be added back: %v", addErr, name, err)
	}
	return fmt.Errorf("%w\nthe previous entry %q is unchanged", addErr, name)
}

// configEntry returns the entry name under mcpServers in the JSON file path, or nil when there is none or the file
// cannot be read.
func configEntry(path, name string) json.RawMessage {
	b, _ := os.ReadFile(path) // empty after an error, which is not JSON either
	var cfg struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return nil
	}
	return cfg.MCPServers[name]
}

// runCLI runs a client command and returns its output in the error.
// cli is a constant of this file, and the arguments are passed without a shell.
func runCLI(ctx context.Context, cli string, args ...string) error {
	cmd := exec.CommandContext(ctx, cli, args...) //nolint:gosec // see above
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s failed: %v\n%s", cli, strings.Join(args[:2], " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// marker is the file setup puts in every skill directory it writes, holding the name of that directory and the version.
// setup replaces or removes only a directory whose marker names it: never a skill of the same name the user wrote,
// nor a copy the user made under another name (cp -R copies the marker too).
const marker = ".postgres-steward-mcp"

// oldMarker is the marker that setup wrote under the project's former name, postgres-dba-mcp 0.4.x; a directory
// carrying it is setup's too, so that upgrading replaces those skills instead of keeping them as the user's own.
const oldMarker = ".postgres-dba-mcp"

// ownedBySetup reports whether the directory name in dir is a skill that setup wrote there.
func ownedBySetup(dir, name string) bool {
	b, err := os.ReadFile(filepath.Join(dir, name, marker))
	if errors.Is(err, fs.ErrNotExist) {
		b, err = os.ReadFile(filepath.Join(dir, name, oldMarker))
	}
	if err != nil {
		return false
	}
	owner, _, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	return owner == name
}

var skillNames, _ = fs.Glob(skills.FS, "*") // sorted; the error is for a malformed pattern

// installSkills writes the embedded skills to the skills directory of c.
func (s *session) installSkills(c *client) error {
	dir, err := clientPath(s.getenv, c.homeEnv, c.skills, "."+c.name+"/skills")
	if err != nil {
		return fmt.Errorf("%s: no home directory for its skills: %w", c.label, err)
	}
	var installed, kept []string
	for _, name := range skillNames {
		dst := filepath.Join(dir, name)
		if _, err := os.Stat(dst); err == nil {
			if !ownedBySetup(dir, name) {
				kept = append(kept, name)
				continue
			}
			if err := os.RemoveAll(dst); err != nil {
				return err
			}
		}
		if err := copySkill(name, dst, s.version); err != nil {
			return fmt.Errorf("%s: install skill %s: %w", c.label, name, err)
		}
		installed = append(installed, name)
	}
	// A skill that an earlier version installed and this one no longer ships would stay forever: remove the
	// directories setup wrote that are not in this version. Links, copies and unmarked directories are left alone.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var removed []string
	for _, e := range entries {
		if !e.IsDir() || slices.Contains(skillNames, e.Name()) || !ownedBySetup(dir, e.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
		removed = append(removed, e.Name())
	}
	if len(installed) > 0 {
		s.say("✓", "%s: skills %s in %s", c.label, strings.Join(installed, ", "), displayPath(dir))
	}
	if len(removed) > 0 {
		s.say("✓", "%s: removed %s, which this version no longer ships", c.label, strings.Join(removed, ", "))
	}
	if len(kept) > 0 {
		s.say("!", "%s: kept your own %s in %s: setup did not write it", c.label, strings.Join(kept, ", "), displayPath(dir))
	}
	return nil
}

// copySkill writes the skill name, its SKILL.md being the only file embedded, and the marker to the directory dst.
func copySkill(name, dst, version string) error {
	text, err := skills.FS.ReadFile(name + "/SKILL.md")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dst, "SKILL.md"), text, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dst, marker), []byte(name+" "+version+"\n"), 0o600)
}
