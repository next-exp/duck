package duck

import (
	"fmt"
	"slices"

	api "github.com/jmbenlloch/next_duck/rpc/api"
	worker "github.com/jmbenlloch/next_duck/rpc/control"
	"google.golang.org/protobuf/proto"
)

// Trigger bitmap order is fixed. An all-zero entry is significant even on
// unused links. Omission is reserved for standalone or historical runs.
const TriggerLinkCount = 4

type triggerLink interface {
	GetHighGainMask() uint32
	comparable
}

func validateTriggerLinks[T triggerLink](links []T) error {
	if len(links) == 0 {
		return nil
	}
	if len(links) != TriggerLinkCount {
		return fmt.Errorf("expected four trigger links in bitmap order, got %d", len(links))
	}
	var zero T
	for i, link := range links {
		if link == zero || link.GetHighGainMask() > 0xfff {
			return fmt.Errorf("trigger link %d requires a 12-bit high gain mask", i)
		}
	}
	return nil
}

func CompileTriggerLinks(links []*api.TriggerLink) ([]*worker.TriggerLink, error) {
	if err := validateTriggerLinks(links); err != nil {
		return nil, err
	}
	var out []*worker.TriggerLink
	for _, link := range links {
		out = append(out, &worker.TriggerLink{Sum: link.Sum, HighGainMask: link.HighGainMask})
	}
	return out, nil
}

func EqualTriggerLinks[T proto.Message](a, b []T) bool {
	return slices.EqualFunc(a, b, func(x, y T) bool { return proto.Equal(x, y) })
}

// AcceptTriggerLinks validates the command independently at the worker.
// Only a decoding GDC calls this during decoder setup.
func (a *WorkerAttempt) AcceptTriggerLinks() ([]*worker.TriggerLink, error) {
	if a == nil {
		return nil, nil
	}
	links := a.Command.GetTriggerLinks()
	if err := validateTriggerLinks(links); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.triggerLinks = nil
	for _, link := range links {
		a.triggerLinks = append(a.triggerLinks, proto.CloneOf(link))
	}
	return links, nil
}
