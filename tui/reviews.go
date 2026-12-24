package tui

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"rota/core"

	"rota/gloss/review"
	glosstui "rota/gloss/tui"
)

// reviewsPage lists the team's requests (core.Requests), those to review first, each with its
// pull requests as a tree and where each stands; ⏎ or v reviews one in gloss, which takes the
// terminal until it is quit, and opens an issue, or a pull request that is merged or not the
// team's, on GitHub. r and m narrow the list to a repository and to a mark, in turn, and
// L to the pull requests that carry every label ticked, on themselves or on an open issue they
// are for. What narrows it is kept until the human changes it, and the pages share it.
func reviewsPage() *browser {
	const name, empty = "Pull requests", "No open pull requests, as GitHub last listed them."
	var q core.ReviewQueue // as the list was last made
	var heads map[string]core.Request
	var steps map[string]core.Step
	var repo, mark core.Filter // what narrows the list; Value "" for all
	var labels []string
	var kept core.ListFilter // as last read or chosen
	var b *browser
	narrowed := func(b *browser) { // the list again from the top, its name saying what narrows it
		b.name, b.empty, b.loaded, b.list, b.focus = name, empty, time.Time{}, nil, false
		var by []string
		for _, s := range append([]string{repo.Label, mark.Value}, labels...) { // a mark by its emoji: the count stays in view
			if s != "" {
				by = append(by, s)
			}
		}
		if len(by) > 0 {
			b.name += " · " + strings.Join(by, " · ")
			b.empty = "No open pull request matches " + strings.Join(by, " and ") + "; r, m and L change what narrows the list."
		}
	}
	// sync takes what narrows the list as last chosen, here or in the pages
	sync := func(c *console) {
		f := c.t.ListFilter(core.ReviewsTab)
		if reflect.DeepEqual(f, kept) {
			return
		}
		kept = f
		repos, marks := core.Filters(c.t.ReviewQueue().PRs)
		find := func(fs []core.Filter, v string) core.Filter {
			if v == "" {
				return core.Filter{}
			}
			if i := slices.IndexFunc(fs, func(x core.Filter) bool { return x.Value == v }); i >= 0 {
				return fs[i]
			}
			return core.Filter{Value: v, Label: v} // chosen, though no pull request has it any more
		}
		repo, mark, labels = find(repos, f.Repo), find(marks, f.Mark), f.Labels
		narrowed(b)
	}
	// keep has the choice kept, for the pages and the next console
	keep := func(c *console) {
		kept = core.ListFilter{Repo: repo.Value, Mark: mark.Value, Labels: labels}.Clean()
		if err := c.t.SetListFilter(core.ReviewsTab, kept); err != nil {
			c.say("what narrows the list is not kept: "+err.Error(), true)
		}
	}
	b = &browser{name: name, empty: empty, wide: true,
		items: func(c *console) []item {
			sync(c)
			q, heads, steps = c.t.ReviewQueue(), map[string]core.Request{}, map[string]core.Step{}
			all := c.t.Requests(time.Now())
			b.start = ""
			var out []item
			n := 0 // the open ones shown
			for i, r := range core.OnlySteps(all, kept) {
				if i > 0 {
					out = append(out, item{})
				}
				head := "request:" + r.Title + r.Ref
				heads[head] = r
				out = append(out, item{id: head, label: or(r.Title, r.Name), st: bold, ref: c.refCell(r.Name), says: r.Says})
				if r.Earlier > 0 {
					id := "earlier:" + r.Ref
					heads[id] = r
					out = append(out, item{id: id, tree: sty(c.pal.Rule(), "├ ") + sty(c.pal.Muted(), "✓  "), label: strconv.Itoa(r.Earlier) + " merged before these", st: c.pal.Muted()})
				}
				shown := r.Steps[r.Earlier:]
				for j, s := range shown {
					steps[s.Ref] = s
					it := item{id: s.Ref, label: s.Title, ref: c.refCell(s.Name), says: s.Says}
					tree, under := branches(shown, j)
					switch s.State {
					case core.StepYours:
						it.saysSt = c.pal.Head()
					case core.StepDone, core.StepOthers:
						it.st, it.saysSt = c.pal.Muted(), c.pal.Muted()
					}
					it.tree, it.under = sty(c.pal.Rule(), tree)+sty(it.st, s.Glyph)+strings.Repeat(" ", 3-width(s.Glyph)), sty(c.pal.Rule(), under)
					if s.State != core.StepDone {
						if n++; s.Turn == 1 || b.start == "" {
							b.start = s.Ref
						}
					}
					out = append(out, it)
				}
			}
			b.count = strconv.Itoa(n) + " · " + core.ForYouText(all)
			return out
		},
		title: func(c *console, id string) string {
			does := "  ⏎ or v reviews it"
			if s, ok := steps[id]; ok && onGitHub(s) {
				does = "  ⏎ or v opens it on GitHub"
			} else if r, ok := heads[id]; ok {
				if id, does = r.Ref, "  ⏎ or v opens it on GitHub"; id == "" {
					id, does = r.Title, ""
				}
			}
			return id + sty(c.pal.Muted(), does)
		},
		doc: func(c *console, id string, w int) doc {
			var text string
			if r, ok := heads[id]; ok {
				text = "# " + or(r.Title, r.Name) + "\n\n" + r.Says + "\n\n"
				for _, s := range r.Steps {
					text += "- " + s.Glyph + " " + s.Title + " (" + s.Name + "): " + s.Says + "\n"
				}
				text += "\n" + r.URL()
			} else {
				text = reviewText(q, heads, steps[id])
			}
			return doc{key: id + strconv.Itoa(w) + c.pal.name + text, build: func() ([]string, []int) { return c.pal.markdown(text, w) }}
		},
		own: func(c *console, b *browser, k key) bool {
			if k.r == 'r' || k.r == 'm' || k.r == 'L' {
				sync(c) // a choice made in the pages since the list was read: change that one
			}
			if k.r == 'r' || k.r == 'm' {
				repos, marks := core.Filters(c.t.ReviewQueue().PRs)
				if k.r == 'r' {
					repo = nextFilter(repos, repo)
				} else {
					mark = nextFilter(marks, mark)
				}
				keep(c)
				narrowed(b)
				return true
			}
			if k.r == 'L' { // each label with how many of the list, by repository and state, carry it
				var values, names []string
				for _, f := range core.LabelFilters(c.t.ReviewQueue().Only(repo.Value, mark.Value).PRs, nil) {
					values, names = append(values, f.Value), append(names, f.Label+" ("+strconv.Itoa(f.N)+")")
				}
				ticked := slices.Clone(labels) // as the list spells them: a label's case may differ between repositories
				for i, l := range ticked {
					if j := slices.IndexFunc(values, func(v string) bool { return strings.EqualFold(v, l) }); j >= 0 {
						ticked[i] = values[j]
					} else { // ticked, though none of them carries it any more
						values, names = append(values, l), append(names, l+" (0)")
					}
				}
				if len(values) == 0 {
					c.say("None of these pull requests or their open issues has a label.", false)
					return true
				}
				c.pickSome("Show those with every label ticked", values, names, ticked, func(on []string) {
					sync(c) // what the pages chose while the picker was open stays
					labels = on
					keep(c)
					narrowed(b)
				})
				return true
			}
			if len(b.list) == 0 || !(k.r == 'v' || k.name == "enter" && !b.focus) {
				return false
			}
			id := b.list[b.sel].id
			s, isStep := steps[id]
			switch r := heads[id]; {
			case isStep && onGitHub(s):
				openURL(c, s.URL())
			case isStep:
				c.review(id)
			case r.Ref != "":
				openURL(c, r.URL())
			}
			return true
		},
		ownHints: []hint{{"⏎ v", "review"}, {"r", "repository"}, {"m", "state"}, {"L", "labels"}},
	}
	return b
}

// onGitHub says whether a step is read on GitHub: there is nothing to review in one that is merged
// or not the team's.
func onGitHub(s core.Step) bool { return s.State == core.StepDone || s.State == core.StepOthers }

// reviewText is a step as the reader shows it: what it is for, where it stands, and how to review it.
func reviewText(q core.ReviewQueue, heads map[string]core.Request, s core.Step) string {
	text := "# " + s.Title + "\n\n"
	for _, r := range heads {
		if r.Ref != "" && slices.ContainsFunc(r.Steps, func(x core.Step) bool { return x.Ref == s.Ref }) {
			text += "**For:** " + r.Name + " " + r.Title + "\n\n"
			break
		}
	}
	text += "**Now:** " + s.Says + "\n\n"
	if onGitHub(s) {
		return text + s.URL()
	}
	for _, m := range s.Marks {
		if m.Name != core.ApprovedLabel { // who merges it is said above
			text += m.Emoji + " " + m.Text + "\n\n"
		}
	}
	for _, p := range q.PRs {
		if p.Ref() == s.Ref && p.Why != "" {
			text += "**Why here:** " + p.Why + "\n\n"
		}
	}
	return text + core.QueueText(q) + "\n\n**⏎** or **v** reviews it commit by commit, with notes beside the code.\n\n" +
		"Your notes stay drafts on GitHub, seen only by you, until you send them (**S** in the review); " +
		"then the agent that wrote the pull request is told, and answers there."
}

// branches are the lines that hang step i of a request's under the ones above it, before its glyph,
// and those that go on beside what its title and what it says wrap to.
func branches(steps []core.Step, i int) (tree, under string) {
	more := func(depth int) bool { // whether another step at depth follows, under the same one
		for _, s := range steps[i+1:] {
			if s.Depth <= depth {
				return s.Depth == depth
			}
		}
		return false
	}
	for d := 0; d < steps[i].Depth; d++ {
		tree += map[bool]string{true: "│ ", false: "  "}[more(d)]
	}
	at := steps[i].Depth
	under = tree + map[bool]string{true: "│ ", false: "  "}[more(at)] +
		map[bool]string{true: "│  ", false: "   "}[i+1 < len(steps) && steps[i+1].Depth > at] // to the one under it
	return tree + map[bool]string{true: "├ ", false: "└ "}[more(at)], under
}

// refCell is a pull request's or an issue's name as a list shows it, its number muted.
func (c *console) refCell(name string) string {
	i := max(0, strings.LastIndex(name, "#"))
	return name[:i] + sty(c.pal.Muted(), name[i:])
}

// nextFilter is the choice after cur, and after the last none: the whole list.
func nextFilter(choices []core.Filter, cur core.Filter) core.Filter {
	i := slices.IndexFunc(choices, func(f core.Filter) bool { return f.Value == cur.Value })
	if cur.Value == "" {
		i = -1
	}
	if i+1 < len(choices) {
		return choices[i+1]
	}
	return core.Filter{}
}

// review shows a pull request in gloss with the console out of the way; a send tells the agent
// that wrote it. Its notes as gloss read them when it opened, the human has seen.
func (c *console) review(ref string) {
	r, err := review.ParseRef(ref, "")
	if err != nil {
		c.sayErr(err)
		return
	}
	client, err := c.t.ReviewClient()
	if err != nil {
		c.sayErr(err)
		return
	}
	opened := time.Now()
	err = c.suspend(func() error {
		return glosstui.Run(c.ctx, client, r, glosstui.Options{OnSend: func(ctx context.Context, rv *review.Review, sent int) error {
			t, err := core.Open(c.root, c.conf)
			if err != nil {
				return err
			}
			approved, err := core.Approved(ctx, client, rv)
			return errors.Join(err, t.ReviewSent(ctx, rv.Ref.Repo(), rv.Ref.Number, sent, approved))
		}})
	})
	if err != nil {
		c.sayErr(err)
	} else {
		c.t.SeenReview(r.Repo(), r.Number, opened)
	}
	c.reread()
}
