package console

import (
	"context"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// fakeMessengerStore is the rig's messenger store: the codes it handed
// out, the member's links and levels, and the venues unlinked.
type fakeMessengerStore struct {
	codes    int
	links    []factoryd.MessengerLink
	levels   map[string]string
	unlinked []string
}

func (f *fakeMessengerStore) IssueMessengerCode(context.Context, string) (string, error) {
	f.codes++
	return strings.Repeat("c", 22), nil
}

func (f *fakeMessengerStore) MessengerLinks(context.Context, string) ([]factoryd.MessengerLink, error) {
	return f.links, nil
}

func (f *fakeMessengerStore) UnlinkMessenger(_ context.Context, _, venue string) error {
	f.unlinked = append(f.unlinked, venue)
	kept := f.links[:0]
	for _, l := range f.links {
		if l.Venue != venue {
			kept = append(kept, l)
		}
	}
	f.links = kept
	return nil
}

func (f *fakeMessengerStore) NotifyLevelsOf(context.Context, string) (map[string]string, error) {
	return f.levels, nil
}

func (f *fakeMessengerStore) SetNotifyLevel(_ context.Context, _, repository, level string) error {
	f.levels[repository] = level
	return nil
}
