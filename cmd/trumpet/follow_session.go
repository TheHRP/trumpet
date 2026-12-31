package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// followAnswerWait is how long a second "trumpet follow" waits for a first
	// answer. Once there is one, it waits until the feed is found.
	followAnswerWait   = 30 * time.Second
	followPollInterval = dropPollInterval
)

const followNotes = `before you follow this feed:
- Your IP address is visible to every peer. Trumpet does not hide it.
- You carry the responsibility for what this feed lists.
- "trumpet drop <dataset>" removes any dataset from your disk at once, with no one's permission.
`

// followSession is the one process that has the data directory open. It follows
// the feed it was started with, and those that later commands hand to it, with one
// swarm client and one hold step.
type followSession struct {
	data           *store.Store
	client         swarm.Client
	disk           *follow.Disk
	clientID       place.ClientID
	stdout, stderr io.Writer

	// followed is set once a feed has passed the class gate.
	followed atomic.Bool
	running  sync.WaitGroup
	// ended gets the reason when a feed loop has failed, or no feed is left.
	ended chan error

	mu sync.Mutex
	// feeds holds every feed by its root Statement ID: two addresses with another
	// feed key hint name the same feed.
	feeds map[string]*followedFeed
}

type followedFeed struct {
	cfg      followConfig
	follower *follow.Follower
	// class and policy are set by begin. The address fixes both.
	class  string
	policy []byte
	// report and warnings hold what the fork check printed, for the terminal of the
	// command that asked for the feed.
	report, warnings bytes.Buffer
	// looping is set once the feed has passed the class gate. updating lets one later
	// command at a time change the feed.
	looping        atomic.Bool
	updating       sync.Mutex
	stdout, stderr io.Writer
}

// errStartingFeed means that another command has just asked for the same feed.
var errStartingFeed = errors.New("this feed is still being looked up")

// add makes the follower of a feed that is not followed yet. Nothing is fetched
// before begin.
func (s *followSession) add(cfg followConfig) (*followedFeed, error) {
	f := &followedFeed{cfg: cfg}
	f.stdout, f.stderr = labelled{s, cfg.address, s.stdout}, labelled{s, cfg.address, s.stderr}
	var err error
	f.follower, err = follow.New(follow.Options{
		Address: cfg.address,
		Client:  s.client,
		Store:   s.data,
		Clock:   followClock,
		Disk:    s.disk,
		// Run adds the feed to the hold step, so nothing but the index is fetched
		// before the class gate.
		Hold: s.holdOptions(cfg),
		OnEvent: func(event follow.Event) {
			// Before the loop starts, startFeed reports a failed check.
			if f.looping.Load() || event.Kind != follow.EventCheckFailed {
				printFollowEvent(event, f.stdout, f.stderr)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.feeds[f.follower.RootStatementID()] != nil {
		f.follower.Leave()
		return nil, errStartingFeed
	}
	s.feeds[f.follower.RootStatementID()] = f
	return f, nil
}

func (s *followSession) holdOptions(cfg followConfig) *follow.HoldOptions {
	return &follow.HoldOptions{ClientID: s.clientID, Budget: cfg.budget, Only: cfg.only, Skip: cfg.skip}
}

// begin finds and verifies the feed and applies the class gate and the fork check.
// For a feed of this command (onWait is nil) it also shows what they found.
func (s *followSession) begin(ctx context.Context, f *followedFeed, onWait func(error)) error {
	// Peers met in the first check must be able to pass records later.
	f.follower.PassRecords()
	held, err := startFeed(ctx, f.follower, s.data, f.stderr, onWait)
	if err != nil {
		return err
	}
	f.class, f.policy = held.Class, held.Policy
	err = checkClass(f.class, f.cfg.acceptClass)
	if err == nil {
		err = checkFork(f.follower, f.cfg.acceptForkHistory, &f.report, &f.warnings)
	}
	if onWait == nil {
		var shown bytes.Buffer
		printFeed(&shown, f.cfg.address, f.class, f.policy)
		shown.Write(f.report.Bytes())
		if err == nil {
			shown.WriteString(followNotes)
		}
		_, _ = f.stdout.Write(shown.Bytes())
		_, _ = f.stderr.Write(f.warnings.Bytes())
	}
	return err
}

// run starts the feed loop. A data directory that has gone ends it early, and that
// ends the session. Any other failure ends only this feed.
func (s *followSession) run(ctx context.Context, f *followedFeed) {
	f.looping.Store(true)
	s.followed.Store(true)
	s.running.Go(func() {
		err := f.follower.Run(ctx)
		switch {
		case ctx.Err() != nil:
		case s.data.CheckPresent() != nil:
			s.end(err)
		case s.remove(f, err):
			fmt.Fprintf(s.stderr, "trumpet follow: the feed %s is no longer followed: %s\n", f.cfg.address, printable(err.Error()))
		}
	})
}

// remove forgets a feed that is not followed after all. others is false when no feed
// is left, and then the session ends with err.
func (s *followSession) remove(f *followedFeed, err error) (others bool) {
	f.follower.Leave()
	s.mu.Lock()
	delete(s.feeds, f.follower.RootStatementID())
	others = len(s.feeds) > 0
	s.mu.Unlock()
	if !others {
		s.end(err)
	}
	return others
}

// answer adds what the command has to show.
func (f *followedFeed) answer(answer store.FollowAnswer) store.FollowAnswer {
	answer.Class, answer.Policy = f.class, f.policy
	answer.Report, answer.Warnings = f.report.Bytes(), f.warnings.Bytes()
	return answer
}

func (s *followSession) end(err error) {
	select {
	case s.ended <- err:
	default: // the first reason counts
	}
}

// takeRequests looks once a second for feeds that other commands hand over. A
// request that its command takes back ends the lookup of its feed.
func (s *followSession) takeRequests(ctx context.Context) {
	taken := make(map[string]context.CancelFunc)
	problem := ""
	for {
		requests, err := s.data.FollowRequests()
		if err != nil && s.data.CheckPresent() != nil {
			s.end(err) // no request can be answered any more
			return
		}
		if err != nil && ctx.Err() == nil && err.Error() != problem {
			problem = err.Error()
			fmt.Fprintf(s.stderr, "trumpet follow: warning: read the waiting requests: %s\n", printable(problem))
		}
		waiting := make(map[string]bool)
		for _, request := range requests {
			waiting[request.Token] = true
			if taken[request.Token] == nil {
				lookup, cancel := context.WithCancel(ctx)
				taken[request.Token] = cancel
				s.running.Go(func() { s.takeRequest(ctx, lookup, request) })
			}
		}
		for token, cancel := range taken {
			if err == nil && !waiting[token] {
				cancel()
				delete(taken, token)
			}
		}
		select {
		case <-ctx.Done():
			for _, cancel := range taken {
				cancel()
			}
			return
		case <-followClock.After(follow.DropCheckInterval):
		}
	}
}

// takeRequest follows the feed of one request, or gives a feed that is followed
// already its new budget and collections, and answers. lookup ends when the command
// takes its request back.
func (s *followSession) takeRequest(ctx, lookup context.Context, request store.FollowRequest) {
	refuse := func(f *followedFeed, err error) {
		answer := store.FollowAnswer{State: store.FollowRefused, Problem: err.Error()}
		if f != nil {
			answer = f.answer(answer)
		}
		_ = s.answer(lookup, request.Token, answer)
	}
	address, err := keys.ParseFeedAddress(request.Address)
	if err == nil {
		err = checkFilters(request.Only, request.Skip)
	}
	if err == nil && request.Budget < place.MinimumBudget/sizeDivisor {
		err = fmt.Errorf("a budget of %d bytes is too small", request.Budget)
	}
	if err != nil {
		refuse(nil, err)
		return
	}
	cfg := followConfig{
		address: address.String(), budget: request.Budget, only: request.Only, skip: request.Skip,
		acceptClass: request.AcceptClass, acceptForkHistory: request.AcceptForkHistory,
	}

	waited := ""
	onWait := func(cause error) {
		if waited != cause.Error() {
			waited = cause.Error()
			_ = s.answer(lookup, request.Token, store.FollowAnswer{State: store.FollowWaiting, Problem: waited})
		}
	}
	var f *followedFeed
	for {
		s.mu.Lock()
		f = s.feeds[address.RootStatementID()]
		s.mu.Unlock()
		if f != nil && f.looping.Load() {
			s.update(ctx, lookup, f, cfg, request.Token, refuse)
			return
		}
		if f == nil {
			if f, err = s.add(cfg); err == nil {
				break
			}
			if !errors.Is(err, errStartingFeed) {
				refuse(nil, err)
				return
			}
		}
		// Whether that command gets through its gate decides what this one does.
		onWait(errStartingFeed)
		select {
		case <-lookup.Done():
			return
		case <-followClock.After(follow.DropCheckInterval):
		}
	}

	fmt.Fprintf(s.stdout, "another trumpet follow asks for the feed %s; looking it up\n", cfg.address)
	// The first look can take minutes, and the command must know that it was taken.
	if err = s.answer(lookup, request.Token, store.FollowAnswer{State: store.FollowWaiting, Problem: "looking it up"}); err == nil {
		err = s.begin(lookup, f, onWait)
	}
	if err == nil {
		err = saveFollowChoices(s.data, cfg, s.stderr)
	}
	if err == nil {
		// Before the first dataset is fetched, so that the command shows the policy
		// first. A command that has gone has shown nothing, so nothing is followed.
		err = f.follower.StartFollowing(func() error {
			return s.answer(lookup, request.Token, f.answer(store.FollowAnswer{State: store.FollowAccepted}))
		})
	}
	if err != nil {
		if !errors.Is(err, errCommandEnded) {
			refuse(f, err) // does nothing when the command has gone
		}
		if ctx.Err() == nil {
			fmt.Fprintf(s.stderr, "trumpet follow: the feed %s is not followed: %s\n", cfg.address, printable(err.Error()))
		}
		s.remove(f, err)
		return
	}
	fmt.Fprintf(s.stdout, "following the feed %s too, with a budget of %d bytes\n", cfg.address, cfg.budget)
	s.run(ctx, f)
}

// update gives a followed feed the budget and collections of a later command.
func (s *followSession) update(ctx, lookup context.Context, f *followedFeed, cfg followConfig, token string, refuse func(*followedFeed, error)) {
	f.updating.Lock()
	defer f.updating.Unlock()
	if err := checkClass(f.class, cfg.acceptClass); err != nil {
		refuse(f, err)
		return
	}
	cfg.address = f.cfg.address // the hint of the new address may differ
	if err := saveFollowChoices(s.data, cfg, s.stderr); err != nil {
		refuse(f, err)
		return
	}
	if err := s.answer(lookup, token, f.answer(store.FollowAnswer{State: store.FollowAccepted})); err != nil {
		return
	}
	f.follower.SetHold(ctx, *s.holdOptions(cfg))
	fmt.Fprintf(s.stdout, "the feed %s now has a budget of %d bytes\n", cfg.address, cfg.budget)
}

// errCommandEnded means that a command has taken its request back.
var errCommandEnded = errors.New("the command that asked for it has ended")

// answer writes one answer. A final answer that cannot be written is tried again for
// as long as the command waits, because it would wait for ever. ctx ends when it no
// longer does.
func (s *followSession) answer(ctx context.Context, token string, answer store.FollowAnswer) error {
	for warned := false; ctx.Err() == nil; {
		err := s.data.AnswerFollow(token, answer)
		if err == nil {
			return nil
		}
		if errors.Is(err, fs.ErrNotExist) || s.data.CheckPresent() != nil {
			break
		}
		if !warned {
			warned = true
			fmt.Fprintf(s.stderr, "trumpet follow: warning: answer the command that asked for a feed: %s\n", printable(err.Error()))
		}
		if answer.State == store.FollowWaiting {
			return nil // another answer follows
		}
		select {
		case <-ctx.Done():
		case <-followClock.After(followPollInterval):
		}
	}
	return errCommandEnded
}

// labelled names the feed in front of each line while more than one is followed.
// Each Write holds whole lines, and is written at once.
type labelled struct {
	session *followSession
	address string
	w       io.Writer
}

func (l labelled) Write(lines []byte) (int, error) {
	l.session.mu.Lock()
	several := len(l.session.feeds) > 1
	l.session.mu.Unlock()
	if !several {
		return l.w.Write(lines)
	}
	var text []byte
	for line := range bytes.Lines(lines) {
		text = fmt.Appendf(text, "[%s] %s", l.address[len(keys.FeedAddressPrefix)+1:][:8], line)
	}
	if _, err := l.w.Write(text); err != nil {
		return 0, err
	}
	return len(lines), nil
}

// handOffFollow has the client that runs on the data directory follow the feed,
// shows what that found, and returns the exit code. When that client has stopped
// before it answered, it returns the opened data directory instead, and this process
// follows the feed itself.
func handOffFollow(ctx context.Context, cfg followConfig, stdout, stderr io.Writer) (*store.Store, int) {
	const command = "trumpet follow"
	fail := func(code int, format string, args ...any) (*store.Store, int) {
		return nil, keysOneLineError(stderr, command, code, "%s", printable(fmt.Sprintf(format, args...)))
	}
	handoff, err := store.RequestFollow(cfg.dataDir, store.FollowRequest{
		Address: cfg.address, Budget: cfg.budget, Only: cfg.only, Skip: cfg.skip,
		AcceptClass: cfg.acceptClass, AcceptForkHistory: cfg.acceptForkHistory,
	})
	if err != nil {
		return fail(1, "ask the client running on this data directory: %v", err)
	}
	defer handoff.Close()
	fmt.Fprintln(stdout, "a client already runs on this data directory; asking it to follow the feed")
	timeout := followClock.After(followAnswerWait)
	timedOut, everAnswered := false, false
	waited := ""
	for {
		answer, answered, err := handoff.Answer()
		if err != nil {
			return fail(1, "read the running client's answer: %v", err)
		}
		everAnswered = everAnswered || answered
		if answered && answer.State != store.FollowWaiting {
			return nil, showFollowAnswer(cfg, answer, stdout, stderr)
		}
		if answered && answer.Problem != waited {
			waited = answer.Problem
			fmt.Fprintf(stderr, "%s: the running client has not found the feed yet: %s; interrupt to give up\n", command, printable(waited))
		}
		data, err := store.OpenExisting(cfg.dataDir)
		if err == nil {
			return data, 0
		}
		if !errors.Is(err, store.ErrAlreadyInUse) {
			return fail(1, "%v", err)
		}
		if timedOut && !everAnswered {
			return fail(1, "the client running on this data directory did not answer in %s, so the feed is not followed; it may be an older version", followAnswerWait)
		}
		select {
		case <-ctx.Done():
			return fail(130, "interrupted; the feed is not followed, unless the running client had just taken it over")
		case <-timeout:
			timedOut = true // the answer may have come during the last wait
		case <-followClock.After(followPollInterval):
		}
	}
}

func showFollowAnswer(cfg followConfig, answer store.FollowAnswer, stdout, stderr io.Writer) int {
	if answer.Class != "" {
		printFeed(stdout, cfg.address, answer.Class, answer.Policy)
	}
	// checkFork has escaped both.
	_, _ = stdout.Write(answer.Report)
	_, _ = stderr.Write(answer.Warnings)
	if answer.State != store.FollowAccepted {
		return keysOneLineError(stderr, "trumpet follow", 1, "%s", printable(answer.Problem))
	}
	fmt.Fprint(stdout, followNotes)
	fmt.Fprintf(stdout, "the running client follows the feed with a budget of %d bytes, until it is stopped; after a restart, give this command again\n", cfg.budget)
	return 0
}
