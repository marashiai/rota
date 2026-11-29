package core

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// The starter team folder: the team's rules, an example secrets file, and rota.conf's starter
// values; the rest of rota.conf is the declarations' defaults. It ships no agents: each one
// is a Markdown file you add to agents/.
//
//go:embed templates
var templates embed.FS

// DefaultBrief is the shift brief, the prompt of every shift: rota's, so every team has the one
// that fits its rota, saying only what the agents need to know of rota (the team folder, the
// journal, notes, the human's mail and chat, what rota does on GitHub). How the team works is the
// human's: their rules.md goes in at {rules}, and each agent's role says what it does.
// Placeholders: {agent} {date} {time} {root} {work} {repos} {host}
// {journal} {inbox} {agents} {weekly} (the agent's fair share of the team pool) {model}
// {shift} (how long its shift lasts: while it makes real progress, checked every
// run_minutes, and to the end of a window it owns) {questions} (its questions to the human that are still open) {pages} (the
// pages' address) {labels} (the team's own labels, from the labels setting) {disk} (what its
// work folder held after its last shift, and its disk cap) {plan} (the open issues in the order
// an agent gave last with rota work-order, each with why) {rules} (the team's rules.md). A role
// and rules.md take them too, but {rules}.
//
//go:embed brief.md
var DefaultBrief string

// Init creates the team folder from the starter files. Existing files are never overwritten.
func Init(root string) error {
	var created, kept int
	err := fs.WalkDir(templates, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel("templates", p)
		dst := filepath.Join(root, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if _, err := os.Stat(dst); err == nil {
			kept++
			return nil
		}
		b, err := templates.ReadFile(p)
		if err != nil {
			return err
		}
		if rel == "rota.conf" { // the starter values, documented with every other setting
			values, err := parseKV(string(b))
			if err != nil {
				return err
			}
			b = []byte(ConfFile(values))
		}
		created++
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		return err
	}
	for _, dir := range []string{agentsDir, journalDir, inboxDir, workDir, logDir, reportsDir, evidenceDir, secretsDir} {
		os.MkdirAll(filepath.Join(root, dir), 0o755)
	}
	os.Chmod(filepath.Join(root, secretsDir), 0o700)
	fmt.Printf("team folder %s: %d files created, %d kept\n", root, created, kept)
	fmt.Println("next: add an agent as agents/<name>.md there, edit rota.conf, then: rota status, rota enable <agent>, rota start")
	return nil
}
