package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/model"
)

// Minecraft writes these itself, so they are right even when a plugin changes
// or hides the join messages. Chat has "<name> " in front, so it cannot match.
var (
	logPrefix  = regexp.MustCompile(`^(?:\[[^\]]*\] ?)+: (?:System chat: )?`)
	colorCode  = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	joinedLine = regexp.MustCompile(`^([^\s\[<]{1,40})\[.*\] logged in with entity id \d+`)
	leftLine   = regexp.MustCompile(`^([^\s\[<]{1,40}) lost connection: `)
)

// readMessage looks at one console line for players and awaited answers.
func (r *Runner) readMessage(line string) {
	line = colorCode.ReplaceAllString(line, "")
	at := logPrefix.FindStringIndex(line)
	if at == nil {
		return
	}
	msg := line[at[1]:]
	r.mu.Lock()
	answer, online := r.answer, r.online
	r.mu.Unlock()
	if answer != nil {
		answer(msg)
	}
	if m := joinedLine.FindStringSubmatch(msg); m != nil {
		if !slices.Contains(online, m[1]) {
			r.setOnline(append(slices.Clone(online), m[1]))
		}
	} else if m := leftLine.FindStringSubmatch(msg); m != nil {
		if i := slices.Index(online, m[1]); i >= 0 {
			r.setOnline(slices.Delete(slices.Clone(online), i, i+1))
		}
	}
}

func (r *Runner) setOnline(names []string) {
	r.mu.Lock()
	r.online = names
	r.mu.Unlock()
	if r.OnPlayers != nil {
		r.OnPlayers(slices.Clone(names))
	}
}

// Online returns who is playing, in the order they joined.
func (r *Runner) Online() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.online)
}

var errNoAnswer = errors.New("the server did not answer")

// ask runs a console command and returns the first message that is its answer.
func (r *Runner) ask(ctx context.Context, command string, timeout time.Duration, isAnswer func(msg string) bool) (string, error) {
	r.asking.Lock()
	defer r.asking.Unlock()
	got := make(chan string, 1)
	listen := func(fn func(string)) {
		r.mu.Lock()
		r.answer = fn
		r.mu.Unlock()
	}
	listen(func(msg string) {
		if strings.HasPrefix(msg, "<") || !isAnswer(msg) { // "<" is a player saying it
			return
		}
		select {
		case got <- msg:
		default:
		}
	})
	defer listen(nil)
	if err := r.Send(command); err != nil {
		return "", err
	}
	select {
	case msg := <-got:
		return msg, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(timeout):
		return "", errNoAnswer
	}
}

// PlayerAction is something to do with a player, by its console command.
type PlayerAction string

const (
	Kick      PlayerAction = "kick"
	Ban       PlayerAction = "ban"
	Unban     PlayerAction = "pardon"
	MakeAdmin PlayerAction = "op"
	DropAdmin PlayerAction = "deop"
	Allow     PlayerAction = "whitelist add"
	Disallow  PlayerAction = "whitelist remove"
)

// Bedrock players have a dot or star in front of their name.
var playerName = regexp.MustCompile(`^[.*]?[A-Za-z0-9_]{1,32}$`)

// ValidPlayerName reports whether name is safe to put in a command.
func ValidPlayerName(name string) bool { return playerName.MatchString(name) }

// answerTimeout leaves time to look a name up at Mojang.
var answerTimeout = 20 * time.Second

func containsAny(s string, parts ...string) bool {
	return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(s, p) })
}

// command returns the console command, past plugins that replace it on Paper.
func command(loader model.Loader, text string) string {
	if loader == model.LoaderPaper {
		return "minecraft:" + text
	}
	return text
}

// Player does something with a player on the running server, and reports whether
// Minecraft did it.
func (r *Runner) Player(ctx context.Context, loader model.Loader, do PlayerAction, name string) error {
	if !ValidPlayerName(name) {
		return fmt.Errorf("%q is not a Minecraft name", name)
	}
	if !r.Status().Ready || !r.Status().Running {
		return errors.New("start the server first")
	}
	msg, err := r.ask(ctx, command(loader, string(do)+" "+name), answerTimeout, func(msg string) bool {
		if containsAny(msg, "Nothing changed", "Player is ", "player does not exist", "No player was found", "Unknown or incomplete command", "Incorrect argument") {
			return true
		}
		return containsAny(msg, "Kicked ", "Banned ", "Unbanned ", "Made ", "Added ", "Removed ") &&
			strings.Contains(strings.ToLower(msg), strings.ToLower(name))
	})
	applog.Result("players", string(do), err, "name", name, "answer", msg)
	switch {
	case err != nil:
		return err
	case strings.Contains(msg, "does not exist"):
		return fmt.Errorf("Minecraft could not find a player called %s; check the spelling and your internet connection", name)
	case strings.Contains(msg, "No player was found"):
		return fmt.Errorf("%s is not online any more", name)
	case strings.Contains(msg, "Unknown or incomplete"), strings.Contains(msg, "Incorrect argument"):
		return fmt.Errorf("the server did not accept the command: %s", msg)
	}
	return nil // done, or it was so already
}

// OnlyAllowed switches the whitelist of the running server on or off.
func (r *Runner) OnlyAllowed(ctx context.Context, loader model.Loader, on bool) error {
	if !r.Status().Ready || !r.Status().Running {
		return errors.New("start the server first")
	}
	word := "off"
	if on {
		word = "on"
	}
	_, err := r.ask(ctx, command(loader, "whitelist "+word), answerTimeout, func(msg string) bool { return strings.HasPrefix(msg, "Whitelist is ") })
	applog.Result("players", "whitelist "+word, err)
	return err
}

// People is who may do what on a server, from the files Minecraft keeps.
type People struct {
	Admins      []string
	Allowed     []string // the whitelist
	Banned      []string
	OnlyAllowed bool // whether the whitelist is on
}

// LoadPeople reads the lists of the server in dir.
func LoadPeople(dir string) (People, error) {
	var p People
	for _, l := range []struct {
		file string
		to   *[]string
	}{{"ops.json", &p.Admins}, {"whitelist.json", &p.Allowed}, {"banned-players.json", &p.Banned}} {
		data, err := os.ReadFile(filepath.Join(dir, l.file))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return p, err
		}
		var entries []struct{ Name string }
		if err := json.Unmarshal(data, &entries); err != nil {
			return p, fmt.Errorf("%s: %w", l.file, err)
		}
		for _, e := range entries {
			if e.Name != "" {
				*l.to = append(*l.to, e.Name)
			}
		}
		sort.Slice(*l.to, func(i, j int) bool { return strings.ToLower((*l.to)[i]) < strings.ToLower((*l.to)[j]) })
	}
	data, err := os.ReadFile(filepath.Join(dir, "server.properties"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	p.OnlyAllowed = ParseProperties(data)["white-list"] == "true"
	return p, nil
}
