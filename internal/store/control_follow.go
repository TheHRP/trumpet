package store

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// A command that waits for its feed touches its request this often, and one that
	// was not touched for followRequestAge belongs to a command that has died. Both
	// are real time, because the file system gives the other half.
	followRequestTouch = 10 * time.Second
	followRequestAge   = time.Minute
)

// FollowRequest is one waiting command's request to follow a feed. The client that
// takes it checks every value again.
type FollowRequest struct {
	Token string
	// Address is the feed address, and Budget the bytes for it.
	Address string
	Budget  int64
	// Only and Skip are collection names, which hold no space.
	Only, Skip  []string
	AcceptClass string
	// AcceptForkHistory follows a fork that its check refuses.
	AcceptForkHistory bool
}

// FollowState says how far the running client is with a FollowRequest.
type FollowState string

const (
	// FollowWaiting means that the feed is not found yet. Another answer follows.
	FollowWaiting FollowState = "waiting"
	// FollowAccepted means that the client follows the feed.
	FollowAccepted FollowState = "following"
	// FollowRefused means that it does not, and Problem says why.
	FollowRefused FollowState = "refused"
)

// FollowAnswer is what the running client did with a FollowRequest.
type FollowAnswer struct {
	State FollowState
	// Problem is the reason of a wait or a refusal.
	Problem string
	// Class and Policy are the feed's class and the exact bytes of its content
	// policy, for the command to show. Class is empty when the feed did not verify.
	Class  string
	Policy []byte
	// Report and Warnings are the lines of the fork check, for the command to show.
	Report, Warnings []byte
}

// FollowHandoff is a feed that waits for the client running on the same data
// directory. It is used without the lock, and writes only its own files in
// control/.
type FollowHandoff struct {
	handoff
	touched time.Time
}

// RequestFollow asks the process that has locked the data directory to follow a
// feed. Close must be called.
func RequestFollow(path string, request FollowRequest) (*FollowHandoff, error) {
	lines := fmt.Sprintf("follow=%s\nspace=%d\n", request.Address, request.Budget)
	for _, field := range []struct{ name, value string }{
		{"only", strings.Join(request.Only, " ")},
		{"skip", strings.Join(request.Skip, " ")},
		{"accept-class", request.AcceptClass},
	} {
		if strings.ContainsAny(field.value, "\r\n") {
			return nil, fmt.Errorf("the value of %s holds a line break", field.name)
		}
		if field.value != "" {
			lines += field.name + "=" + field.value + "\n"
		}
	}
	if request.AcceptForkHistory {
		lines += "accept-fork-history=yes\n"
	}
	s, err := open(path, false, false)
	if err != nil {
		return nil, err
	}
	h := &FollowHandoff{handoff: handoff{store: s}, touched: time.Now()}
	s.mu.Lock()
	if err = s.checkOpenLocked(); err == nil {
		err = h.writeLocked(lines)
	}
	s.mu.Unlock()
	if err != nil {
		h.Close()
		return nil, err
	}
	return h, nil
}

// Answer returns the running client's newest answer. ok is false until there is one.
// Call it often: it also shows the client that the command still waits.
// A client that starts removes old requests, so one that is gone without a final
// answer is written again.
func (h *FollowHandoff) Answer() (answer FollowAnswer, ok bool, err error) {
	s := h.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpenLocked(); err != nil {
		return answer, false, err
	}
	// The request is looked for first: the client writes its final answer before it
	// removes the request.
	_, requestErr := s.readControlLocked(h.token+".request", controlRequestHeader)
	fields, err := s.readControlLocked(h.token+".ack", controlAckHeader)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return answer, false, err
	}
	if err == nil {
		answer = FollowAnswer{State: FollowState(fields["state"]), Problem: fields["problem"], Class: fields["class"]}
		for name, value := range map[string]*[]byte{"policy": &answer.Policy, "report": &answer.Report, "warnings": &answer.Warnings} {
			if *value, err = base64.StdEncoding.DecodeString(fields[name]); err != nil {
				return answer, false, fmt.Errorf("the running client's answer is damaged: %s: %w", name, err)
			}
		}
		if answer.State != FollowWaiting {
			return answer, true, nil
		}
		ok = true
	}
	if errors.Is(requestErr, fs.ErrNotExist) || time.Since(h.touched) >= followRequestTouch {
		h.touched = time.Now()
		return answer, ok, s.writeControlLocked(h.token+".request", h.text)
	}
	return answer, ok, nil
}

// FollowRequests lists the feeds that commands wait for. It skips a request without
// an address or a readable budget, one whose command has died, and one that has its
// final answer already.
func (s *Store) FollowRequests() ([]FollowRequest, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var requests []FollowRequest
	err := s.eachRequestLocked(func(token string, fields map[string]string) {
		budget, err := parseDecimal(fields["space"])
		if err != nil || fields["follow"] == "" {
			return
		}
		info, err := os.Lstat(filepath.Join(s.root, "control", token+".request"))
		if err != nil || time.Since(info.ModTime()) >= followRequestAge {
			return
		}
		if ack, err := s.readControlLocked(token+".ack", controlAckHeader); err == nil && FollowState(ack["state"]) != FollowWaiting {
			return
		}
		requests = append(requests, FollowRequest{
			Token: token, Address: fields["follow"], Budget: budget,
			Only: strings.Fields(fields["only"]), Skip: strings.Fields(fields["skip"]), AcceptClass: fields["accept-class"],
			AcceptForkHistory: fields["accept-fork-history"] == "yes",
		})
	})
	return requests, err
}

// AnswerFollow answers a request, and removes it unless the answer is
// FollowWaiting. The error is fs.ErrNotExist when the command has taken its request
// back. Once the command can read the answer there is no error, also when something
// after that failed: the command acts on it.
func (s *Store) AnswerFollow(token string, answer FollowAnswer) error {
	if !validPathComponent(token) {
		return fmt.Errorf("%w: invalid control token", ErrInvalidPath)
	}
	text := fmt.Sprintf("%s\nstate=%s\n", controlAckHeader, answer.State)
	if answer.Problem != "" {
		text += "problem=" + strings.Join(strings.Fields(answer.Problem), " ") + "\n"
	}
	if answer.Class != "" {
		text += "class=" + answer.Class + "\n"
		for _, field := range []struct {
			name  string
			value []byte
		}{{"policy", answer.Policy}, {"report", answer.Report}, {"warnings", answer.Warnings}} {
			text += field.name + "=" + base64.StdEncoding.EncodeToString(field.value) + "\n"
		}
	}
	s.mu.Lock()
	err := s.checkOpenLocked()
	if err == nil {
		_, err = s.confinedFile(filepath.Join("control", token+".request"), true)
	}
	if err == nil {
		err = s.writeControlLocked(token+".ack", text)
		if err != nil {
			path, pathErr := s.confinedFile(filepath.Join("control", token+".ack"), true)
			if written, readErr := os.ReadFile(path); pathErr == nil && readErr == nil && string(written) == text {
				err = nil
			}
		}
	}
	s.mu.Unlock()
	if err == nil && answer.State != FollowWaiting {
		// The command removes it too.
		_ = s.removeControl(token + ".request")
	}
	return err
}
