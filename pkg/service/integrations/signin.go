package integrations

// Sign in with Claude: the owner opens a link, pastes the code back, and Paranoia keeps the token only after Claude has answered with it. The Claude program runs in a walled
// container of its own (SignInBox). There is one open sign-in, held in memory: the code and the token are never written anywhere but the vault (the token).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// SignInBox runs one program in a walled container that reaches only the given hosts (pkg/launcher SignIn, wired by cmd/ao).
type SignInBox interface {
	// Ready says whether such a container can be started on this machine now.
	Ready(ctx context.Context) error
	// Start starts argv in the container name; by is the person it is for. The process and its wall are gone when Close returns.
	Start(ctx context.Context, name string, by int64, hosts, env, argv []string) (SignInProcess, error)
	// Cleanup removes what an earlier run of the app left and says for whom each was.
	Cleanup(ctx context.Context) ([]int64, error)
}

// SignInProcess is a running program: Read is its standard output, Write its standard input. Wait is called after the output's end.
type SignInProcess interface {
	io.ReadWriteCloser
	CloseInput() error
	Wait() (exit int, err error)
}

// The states of a sign-in.
const (
	SignInStarting  = "starting"  // no link yet
	SignInOpen      = "open"      // the link is shown; waiting for the code
	SignInAnswering = "answering" // the code is in the program
	SignInProving   = "proving"   // a token came; asking Claude with it
	SignInDone      = "done"      // the token is saved
	SignInEnded     = "ended"     // ended; the words say why, and whether a token was saved
)

// signedInWords is the outcome of the check of a token that was proven.
const signedInWords = "Claude answered with this token."

// SignInView is what the page shows of a sign-in. Version counts its changes, so a page knows when to load again.
type SignInView struct {
	ID, State, Link, Note, Words string
	Provider, Module, Title      string
	Next                         string
	Adding                       bool
	Version, Minutes             int
}

// Live says that the sign-in has not ended.
func (v SignInView) Live() bool { return v.State != SignInDone && v.State != SignInEnded }

var (
	errSignInTime     = errors.New("no code arrived in time")
	errSignInCancel   = errors.New("cancelled")
	errSignInReplaced = errors.New("another sign-in was started")
)

type signIn struct {
	view   SignInView
	by     int64
	spec   integrations.SignIn
	auth   integrations.AuthKind
	proc   SignInProcess
	saving bool
	cancel context.CancelCauseFunc
	done   chan struct{}
}

// SignIns is the service behind the sign-in page.
type SignIns struct {
	Providers  *Providers
	Box        SignInBox
	Base       context.Context // ends with the app; nil: never
	Limit      time.Duration   // from the start to the token; 0: 10 minutes
	ProofLimit time.Duration   // Claude's answer; 0: 90 seconds

	starting sync.Mutex // one Start at a time
	mu       sync.Mutex // guards cur, old and every signIn's view, proc and saving
	cur      *signIn
	old      []*signIn // the last ended ones, so their pages can still say what happened
}

func (s *SignIns) limit() time.Duration {
	if s.Limit > 0 {
		return s.Limit
	}
	return 10 * time.Minute
}

// Start opens a sign-in for a new provider of a module (provider "" or a free name), or, with change set, for the key of an existing one. An open sign-in is cancelled first.
// Everything that can refuse does so before anything is started.
func (s *SignIns) Start(ctx context.Context, by int64, module, provider string, change bool, next string) (string, error) {
	ps := s.Providers
	if ps.Broker == nil || ps.Vault == nil {
		return "", ps.noBroker()
	}
	s.starting.Lock()
	defer s.starting.Unlock()
	if change {
		p, err := ps.UoW.Read().Providers().Get(ctx, provider)
		if err != nil {
			return "", err
		}
		if p.Key == nil || p.Module == "" {
			return "", contract.Refuse(409, "%s names no key credential; it was added by hand. Add it again from its module to sign in.", provider)
		}
		if err := signInTakes(p); err != nil {
			return "", err
		}
		module = p.Module
	}
	mod, err := ps.Module(ctx, module)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(mod.Manifest.Auth, func(o integrations.AuthOption) bool { return o.SignIn != nil })
	if i < 0 {
		return "", contract.Refuse(422, "The module %s offers no sign-in; paste its key instead.", module)
	}
	opt := mod.Manifest.Auth[i]
	if !change {
		if provider == "" {
			provider = integrations.DefaultProviderName(module, mod.Manifest, opt.Kind)
		}
		if err := integrations.ValidateProviderName(provider); err != nil {
			return "", err
		}
		if _, err := ps.UoW.Read().Providers().Get(ctx, provider); err == nil {
			return "", contract.Refuse(409, "A model provider named %s exists already. Sign in from its page (Change the key), or give the new one another name.", provider)
		} else if Code(err) != 404 {
			return "", err
		}
	}
	hosts := slices.Clone(opt.SignIn.Hosts)
	if !change {
		hosts = append(hosts, mod.Manifest.Hosts()...) // what runs of the new provider will reach
	}
	if err := ps.neverHit(ctx, ps.UoW.Read(), module, hosts); err != nil {
		return "", err
	}
	if s.Box == nil {
		return "", contract.Refuse(503, "Signing in is not set up on this instance. Paste a token instead.")
	}
	if err := s.Box.Ready(ctx); err != nil {
		return "", contract.Refuse(503, "Claude cannot sign in on this machine now: %s. Nothing was started.", strings.TrimSuffix(err.Error(), "."))
	}

	s.mu.Lock()
	prev := s.cur
	s.mu.Unlock()
	if prev != nil {
		s.stop(prev, errSignInReplaced)
	}

	return s.open(&signIn{by: by, spec: *opt.SignIn, auth: opt.Kind, done: make(chan struct{}), view: SignInView{State: SignInStarting,
		Provider: provider, Module: module, Title: mod.Manifest.Title, Next: next, Adding: !change, Minutes: int(s.limit().Minutes())}}), nil
}

// signInTakes refuses a provider that keeps something else than a subscription token: a sign-in would write its token where the API key is, which stays with the broker.
func signInTakes(p integrations.Provider) error {
	if p.Auth != integrations.AuthAnthropicOAuth {
		return contract.Refuse(422, "%s does not use a Claude subscription token, so it cannot be signed in to. Paste its new key instead. Nothing was changed.", p.Name)
	}
	return nil
}

// open makes in the current sign-in and runs it.
func (s *SignIns) open(in *signIn) string {
	base := s.Base
	if base == nil {
		base = context.Background()
	}
	run, cancel := context.WithCancelCause(base)
	id := make([]byte, 12)
	rand.Read(id)
	in.cancel, in.view.ID = cancel, hex.EncodeToString(id)
	s.mu.Lock()
	if s.cur != nil {
		s.old = append(s.old, s.cur)
		if len(s.old) > 8 {
			s.old = s.old[1:]
		}
	}
	s.cur = in
	s.mu.Unlock()
	go s.run(run, in)
	return in.view.ID
}

func (s *SignIns) find(by int64, id string) *signIn {
	for _, in := range append([]*signIn{s.cur}, s.old...) {
		if in != nil && in.view.ID == id && in.by == by {
			return in
		}
	}
	return nil
}

// View is one sign-in of this person; false when the app knows none of that id (it restarted, or many came after it).
func (s *SignIns) View(by int64, id string) (SignInView, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if in := s.find(by, id); in != nil {
		return in.view, true
	}
	return SignInView{}, false
}

var codeRe = regexp.MustCompile(`^[!-~]{4,1000}$`)

// Code hands the pasted code to the program. No refusal repeats it.
func (s *SignIns) Code(by int64, id, code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := s.find(by, id)
	switch {
	case in == nil || !in.view.Live():
		return contract.Refuse(409, "This sign-in is no longer open. Start again.")
	case in.view.State != SignInOpen:
		return contract.Refuse(409, "This sign-in is not waiting for a code now.")
	case !codeRe.MatchString(code):
		return contract.Refuse(422, "That is not a code: copy the whole code from Claude's page, with no spaces or line breaks.")
	}
	if _, err := io.WriteString(in.proc, code+"\n"); err != nil {
		return contract.Refuse(409, "The code could not be handed over: the sign-in has ended. Start again.")
	}
	s.change(in, SignInAnswering, "")
	return nil
}

// Cancel ends the sign-in and returns when its container and network are gone.
func (s *SignIns) Cancel(by int64, id string) error {
	s.mu.Lock()
	in := s.find(by, id)
	s.mu.Unlock()
	if in == nil {
		return contract.Refuse(409, "This sign-in is no longer open.")
	}
	s.stop(in, errSignInCancel)
	return nil
}

func (s *SignIns) stop(in *signIn, cause error) {
	in.cancel(cause)
	<-in.done
}

// change is called with mu held.
func (s *SignIns) change(in *signIn, state, note string) {
	in.view.State, in.view.Note = state, note
	in.view.Version++
}

func (s *SignIns) set(in *signIn, state, note string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.change(in, state, note)
}

func (s *SignIns) run(ctx context.Context, in *signIn) {
	defer close(in.done)
	defer in.cancel(nil)
	words, saved := s.signIn(ctx, in)
	state := SignInDone
	if words != "" {
		state = SignInEnded
	}
	how := "signed in; " + signedInWords + " The token is saved."
	switch {
	case words != "" && saved:
		how = "saved the token, but did not finish: " + words
	case words != "":
		how = "ended with no token saved by it: " + words
	}
	s.record(context.WithoutCancel(ctx), in.by, "Claude sign-in for model provider "+in.view.Provider+" "+how)
	s.mu.Lock()
	in.proc, in.view.Link, in.view.Words = nil, "", words
	s.change(in, state, "")
	s.mu.Unlock()
}

func (s *SignIns) record(ctx context.Context, by int64, summary string) {
	err := s.Providers.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "provider.signin", Link: "/integrations/providers", Summary: summary})
	})
	if err != nil {
		log.Printf("sign-in: the history row is not written: %v", err)
	}
}

func spanWords(d time.Duration) string {
	if d >= 2*time.Minute {
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
	return fmt.Sprintf("%d seconds", int(math.Ceil(d.Seconds())))
}

// stopped is the words of a cancelled context.
func (s *SignIns) stopped(ctx context.Context) string {
	switch context.Cause(ctx) {
	case errSignInTime:
		return "No code was accepted within " + spanWords(s.limit()) + " of the start, so the sign-in was ended."
	case errSignInCancel:
		return "You cancelled it."
	case errSignInReplaced:
		return "Another sign-in was started, which ended this one."
	}
	return "Paranoia is stopping."
}

// signIn does the whole of it. words is "" when the token is saved and all is well, else what happened; saved says that the token is in the vault.
func (s *SignIns) signIn(ctx context.Context, in *signIn) (words string, saved bool) {
	name := "ao-signin-" + in.view.ID
	token, why := s.token(ctx, in, name+"-login")
	if why != "" {
		return why, false
	}
	s.set(in, SignInProving, "")
	if why := s.prove(ctx, in, name+"-proof", token); why != "" {
		return why + " Nothing was saved.", false
	}
	s.mu.Lock()
	in.saving = ctx.Err() == nil
	s.mu.Unlock()
	if !in.saving {
		return s.stopped(ctx), false
	}
	return s.save(context.WithoutCancel(ctx), in, token)
}

// token runs `setup-token` until it prints the token.
func (s *SignIns) token(ctx context.Context, in *signIn, name string) (string, string) {
	ctx, cancel := context.WithTimeoutCause(ctx, s.limit(), errSignInTime)
	defer cancel()
	proc, err := s.Box.Start(ctx, name, in.by, in.spec.Hosts, claudeEnv, loginCommand())
	if err != nil {
		if ctx.Err() != nil {
			return "", s.stopped(ctx)
		}
		return "", startWords(err)
	}
	defer proc.Close()
	s.mu.Lock()
	in.proc = proc
	s.mu.Unlock()
	chunks := make(chan []byte)
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		defer close(chunks)
		for {
			b := make([]byte, 4096)
			n, err := proc.Read(b)
			if n > 0 {
				select {
				case chunks <- b[:n]:
				case <-quit:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	var out []byte
	for {
		var chunk []byte
		var more bool
		select {
		case <-ctx.Done():
			return "", s.stopped(ctx)
		case chunk, more = <-chunks:
		}
		if !more {
			if ctx.Err() != nil {
				return "", s.stopped(ctx)
			}
			return "", "The Claude program ended without giving a token."
		}
		if out = append(out, chunk...); len(out) > 1<<20 {
			return "", "The Claude program printed more than a sign-in does."
		}
		sc := readScreen(out)
		switch {
		case sc.token != "":
			return sc.token, ""
		case sc.retry && !sc.badCode:
			return "", "The Claude program could not finish the sign-in with Claude's servers."
		case sc.retry:
			out = nil
			s.mu.Lock()
			in.view.Link = ""
			s.change(in, SignInAnswering, "Claude did not accept that code. It may be incomplete, expired or already used. Open the link again and paste the new code.")
			s.mu.Unlock()
			if _, err := io.WriteString(proc, "\n"); err != nil {
				return "", "The Claude program ended without giving a token."
			}
		case sc.link != "" && in.view.Link == "": // a redraw after the code was typed still holds the old link
			out = nil
			s.mu.Lock()
			in.view.Link = sc.link
			note := in.view.Note
			s.change(in, SignInOpen, note)
			s.mu.Unlock()
		}
	}
}

// prove asks Claude one short question with the token, in a container that reaches only what runs reach.
func (s *SignIns) prove(ctx context.Context, in *signIn, name, token string) string {
	limit := s.ProofLimit
	if limit <= 0 {
		limit = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	late := func() string {
		if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			return "Claude did not answer within " + spanWords(limit) + "."
		}
		return s.stopped(ctx)
	}
	mod, err := s.Providers.Module(ctx, in.view.Module)
	if err != nil {
		return strings.TrimSuffix(err.Error(), ".") + "."
	}
	proc, err := s.Box.Start(ctx, name, in.by, mod.Manifest.Hosts(), claudeEnv, askCommand(in.spec.Model))
	if err != nil {
		if ctx.Err() != nil {
			return late()
		}
		return startWords(err)
	}
	defer proc.Close()
	type result struct {
		out  []byte
		exit int
		err  error
	}
	got := make(chan result, 1)
	go func() {
		if _, err := io.WriteString(proc, token+"\n"); err != nil {
			log.Printf("sign-in: the proof took no input: %v", err)
		}
		proc.CloseInput()
		out, _ := io.ReadAll(io.LimitReader(proc, 1<<20))
		exit, err := proc.Wait()
		got <- result{out, exit, err}
	}()
	select {
	case <-ctx.Done():
		return late()
	case r := <-got:
		if ctx.Err() != nil {
			return late()
		}
		return readAnswer(r.out, r.exit)
	}
}

func startWords(err error) string {
	log.Printf("sign-in: the container did not start: %v", err)
	return "The sign-in container could not be started; the app's log says why."
}

// save keeps a proven token: a new provider as Add makes it, or the next version of its key.
func (s *SignIns) save(ctx context.Context, in *signIn, token string) (words string, saved bool) {
	ps := s.Providers
	var c integrations.Check
	var err error
	if in.view.Adding {
		var got Added
		got, err = ps.add(ctx, in.by, in.view.Module, in.auth, in.view.Provider, token, signedInWords)
		c = got.Check
		if got.Provider.ID != 0 { // the provider exists now: starting again is for its key
			defer func() {
				if words != "" {
					s.mu.Lock()
					in.view.Adding = false
					s.mu.Unlock()
				}
			}()
			var after keySaved
			if err != nil && !errors.As(err, &after) {
				return "Claude answered, but the token was not saved. The provider " + in.view.Provider + " was added without it: open it and sign in again. " + err.Error(), false
			}
		}
	} else {
		c, err = ps.setKey(ctx, in.by, in.view.Provider, token, signedInWords)
	}
	var after keySaved
	switch {
	case errors.As(err, &after):
		log.Printf("sign-in: the token is saved; the check is not recorded: %v", err)
		return "The token is saved, but the outcome of its check could not be recorded. Press Check on the provider's page.", true
	case err != nil:
		return "Claude answered, but nothing was saved, so sign in again: " + strings.TrimSuffix(err.Error(), ".") + ".", false
	case !c.OK:
		return "The token is saved, but: " + c.Text, true
	}
	return "", true
}

// Cleanup removes what an earlier run of the app left behind, with a history row for each sign-in it ended.
func (s *SignIns) Cleanup(ctx context.Context) error {
	if s.Box == nil {
		return nil
	}
	who, err := s.Box.Cleanup(ctx)
	for _, by := range who {
		s.record(ctx, by, "Claude sign-in ended with no token saved by it: Paranoia restarted.")
	}
	return err
}
