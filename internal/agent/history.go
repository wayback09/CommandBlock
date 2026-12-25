package agent

import (
	"fmt"
	"strings"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/history"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

func (s *session) history() *history.Log { return history.For(s.r.Store, s.projectID) }

// keepCurrentVersion saves changes made since the last version, before the AI
// makes its own. A problem with the history never stops the work itself.
func (s *session) keepCurrentVersion() {
	if err := s.history().Baseline(); err != nil {
		applog.Error("history", "could not save the current version", "server", s.projectID, "err", err)
	}
}

func (s *session) saveVersion(title, check string) {
	title, _, _ = strings.Cut(strings.TrimSpace(title), "\n")
	if title == "" {
		title = "Changes by the AI"
	}
	err := s.history().Save(cutText(title, 200), history.ByAI, check)
	applog.Result("history", "saved a version", err, "server", s.projectID, "check", check)
}

func (s *session) saveChecked(report server.CheckReport) {
	check := history.Broken
	if !s.eulaAccepted {
		check = ""
	} else if report.Ready {
		check = history.Works
	}
	s.saveVersion(s.summary, check)
}

// historyNote tells the AI what was done to this server before.
func (s *session) historyNote() string {
	entries, err := s.history().List()
	if err != nil || len(entries) == 0 {
		return ""
	}
	return "\n\nEarlier versions of this server, newest last:\n" + describeVersions(entries, 8) +
		"Keep what they set up unless the plan says otherwise. If one of your changes breaks something, use view_history, compare_version and restore_file."
}

// sinceLastWorking shows a repair what changed since the server last started.
func (s *session) sinceLastWorking() string {
	l := s.history()
	entries, err := l.List()
	if err != nil || len(entries) < 2 {
		return ""
	}
	good, ok := history.LastWorking(entries[:len(entries)-1])
	if !ok {
		return ""
	}
	changes, err := l.Since(good)
	if err != nil || len(changes) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\nVersion %d of this server did start. Look for the cause in what changed since then (- before, + now):\n%s\n"+
		"restore_file puts one file back as it was in version %d.", good.ID, l.Text(changes, 6000), good.ID)
}

func describeVersions(entries []history.Entry, n int) string {
	var b strings.Builder
	for _, e := range entries[max(0, len(entries)-n):] {
		fmt.Fprintf(&b, "%d. %s", e.ID, cutText(e.Title, 200))
		switch e.Check {
		case history.Works:
			b.WriteString(" [started]")
		case history.Broken:
			b.WriteString(" [did not start]")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func viewHistoryTool() Tool {
	return fnTool("view_history", "List the saved versions of this server, whether each one started, and which files it changed.", map[string]any{})
}

func compareVersionTool() Tool {
	return fnTool("compare_version", "Show what changed in the server files since a saved version.",
		map[string]any{
			"version": map[string]any{"type": "integer", "description": "Number from view_history"},
			"path":    map[string]any{"type": "string", "description": "Only this file (optional)"},
		},
		"version",
	)
}

func restoreFileTool() Tool {
	return fnTool("restore_file", "Put one config or generated source file back as it was in a saved version.",
		map[string]any{
			"version": map[string]any{"type": "integer", "description": "Number from view_history"},
			"path":    map[string]any{"type": "string"},
		},
		"version", "path",
	)
}

func (s *session) toolViewHistory() (string, error) {
	l := s.history()
	entries, err := l.List()
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	if len(entries) == 0 {
		return "There are no saved versions yet.", nil
	}
	var b strings.Builder
	for i := max(0, len(entries)-20); i < len(entries); i++ {
		b.WriteString(describeVersions(entries[i:i+1], 1))
		changes := l.Changes(entries, i)
		for j, c := range changes {
			if j == 15 {
				fmt.Fprintf(&b, "   and %d more files\n", len(changes)-j)
				break
			}
			b.WriteString("   " + c.How + " " + c.Path + "\n")
		}
	}
	return b.String(), nil
}

func (s *session) toolCompareVersion(rawArgs string) (string, error) {
	var args struct {
		Version int    `json:"version"`
		Path    string `json:"path"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	l := s.history()
	entries, err := l.List()
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	for _, e := range entries {
		if e.ID != args.Version {
			continue
		}
		changes, err := l.Since(e)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		if args.Path != "" {
			clean, err := workspace.CleanRel(args.Path)
			if err != nil {
				return "Error: " + err.Error(), nil
			}
			var one []history.Change
			for _, c := range changes {
				if c.Path == clean {
					one = append(one, c)
				}
			}
			changes = one
		}
		if len(changes) == 0 {
			return "Nothing changed since that version.", nil
		}
		return "- before, + now\n" + l.Text(changes, 12000), nil
	}
	return fmt.Sprintf("Error: there is no version %d; see view_history", args.Version), nil
}

func (s *session) toolRestoreFile(rawArgs string) (string, error) {
	var args struct {
		Version int    `json:"version"`
		Path    string `json:"path"`
	}
	if err := unmarshalArgs(rawArgs, &args); err != nil {
		return "Error: " + err.Error(), nil
	}
	clean, err := workspace.CleanRel(args.Path)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	content, err := s.history().Content(args.Version, clean)
	if err != nil {
		return "Error: " + err.Error(), nil
	}
	_, msg := s.saveWorkspaceFile(clean, content)
	return msg, nil
}
