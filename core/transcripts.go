package core

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Claude reports one weekly window for the whole subscription, in whole percents. Whatever else
// uses Claude while a shift runs, such as the human's own Claude Code sessions, raises it too,
// and the shift running when it steps would take the whole step. So a shift is charged only its
// part of a rise: its part of what Claude Code used on this machine between the two readings,
// read from the transcripts Claude Code keeps, each model's tokens weighted by its price. Use
// this machine cannot see, on claude.ai or on another machine, still counts as the shift's.

// claudeProjects is where Claude Code keeps its transcripts, a folder for each working folder.
var claudeProjects = "~/.claude/projects"

// inputPrices is Claude's API price in dollars per million input tokens, by the start of the
// model's id: the first that matches counts. How the subscription's windows weigh models is not
// published, and the prices are the closest measure of it. A model not listed counts nothing.
var inputPrices = []struct {
	model string
	usd   float64
}{
	{"claude-fable-5-2", 8}, {"claude-mythos-5-2", 8}, {"claude-fable", 10}, {"claude-mythos", 10},
	{"claude-opus-5-5", 4}, {"claude-opus", 5},
	{"claude-sonnet-4", 3}, {"claude-sonnet", 2},
	{"claude-haiku-4", 1}, {"claude-haiku", 0.1},
}

func inputPrice(model string) float64 {
	for _, p := range inputPrices {
		if strings.HasPrefix(model, p.model) {
			return p.usd
		}
	}
	return 0
}

// shiftRise is the part of the weekly window's rise from before to after that a's shift used.
func (t *Team) shiftRise(a *Agent, before, after *Usage) float64 {
	rise := max(0, after.Weekly-before.Weekly) // the rolling window may drop old usage meanwhile
	if rise == 0 {
		return 0
	}
	projects := claudeProjects
	if strings.HasPrefix(projects, "~/") {
		home, _ := os.UserHomeDir()
		projects = filepath.Join(home, projects[2:])
	}
	return rise * shiftPart(projects, t.Path(a.WorkDir), before.Read, after.Read)
}

// shiftPart is the part of what Claude Code used on this machine from from to to that ran in
// work, the shift's work folder, or in a folder within it. It is 1 when none of it ran there,
// as for a shift on another host: what cannot be split stays the shift's.
func shiftPart(projects, work string, from, to time.Time) float64 {
	works := []string{work}
	if real, err := filepath.EvalSymlinks(work); err == nil && real != work {
		works = append(works, real) // Claude Code records the folder the system resolves
	}
	seen := map[string]bool{} // Claude Code writes a message's usage once for each of its blocks
	var own, all float64
	filepath.WalkDir(projects, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if info, err := d.Info(); err != nil || info.ModTime().Before(from) {
			return nil // nothing in it is that recent
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		r := bufio.NewReader(f)
		for {
			line, err := r.ReadBytes('\n')
			var e struct {
				Type      string    `json:"type"`
				Timestamp time.Time `json:"timestamp"`
				Cwd       string    `json:"cwd"`
				Message   struct {
					ID    string `json:"id"`
					Model string `json:"model"`
					Usage struct {
						In         int `json:"input_tokens"`
						Out        int `json:"output_tokens"`
						CacheRead  int `json:"cache_read_input_tokens"`
						CacheWrite int `json:"cache_creation_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
			}
			if bytes.Contains(line, []byte(`"type":"assistant"`)) && json.Unmarshal(line, &e) == nil && e.Type == "assistant" &&
				!e.Timestamp.Before(from) && !e.Timestamp.After(to) && !seen[e.Message.ID] {
				seen[e.Message.ID] = true
				u := e.Message.Usage
				used := inputPrice(e.Message.Model) * tokenWeight(u.In, u.Out, u.CacheRead, u.CacheWrite)
				all += used
				for _, w := range works {
					if e.Cwd == w || strings.HasPrefix(e.Cwd, w+string(filepath.Separator)) {
						own += used
						break
					}
				}
			}
			if err != nil {
				return nil
			}
		}
	})
	if own == 0 {
		return 1
	}
	return own / all
}
