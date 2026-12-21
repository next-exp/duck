package duck

import (
	"fmt"
	"math/bits"
	"slices"
	"strconv"

	api "github.com/jmbenlloch/next_duck/rpc/api"
	worker "github.com/jmbenlloch/next_duck/rpc/control"
	"google.golang.org/protobuf/proto"
)

const SipmFEBCount = 56

// CompileSipmReadout keeps one entry per FEB, including explicitly disabled
// boards. An omitted layout and an explicitly empty layout are distinct.
func CompileSipmReadout(layout *api.SipmReadout) (*worker.SipmReadout, error) {
	if layout == nil {
		return nil, nil
	}
	out := &worker.SipmReadout{}
	var seen [SipmFEBCount]bool
	for _, feb := range layout.Febs {
		if feb == nil {
			return nil, fmt.Errorf("missing SiPM FEB entry")
		}
		if feb.FebId >= SipmFEBCount {
			return nil, fmt.Errorf("SiPM FEB ID %d outside 0–55", feb.FebId)
		}
		if seen[feb.FebId] {
			return nil, fmt.Errorf("duplicate SiPM FEB %d", feb.FebId)
		}
		seen[feb.FebId] = true
		mask, err := strconv.ParseUint(feb.ChannelMask, 16, 64)
		if len(feb.ChannelMask) != 16 || err != nil {
			return nil, fmt.Errorf("SiPM FEB %d channel mask must contain exactly 16 hexadecimal digits", feb.FebId)
		}
		out.Febs = append(out.Febs, &worker.SipmFeb{FebId: feb.FebId, ChannelMask: mask})
	}
	slices.SortFunc(out.Febs, func(a, b *worker.SipmFeb) int { return int(a.FebId) - int(b.FebId) })
	return out, nil
}

// SipmReadout validates the reserved ordering before acknowledging it. The
// returned electronics IDs are sorted by FEB then channel. nil means omitted.
func (a *WorkerAttempt) SipmReadout() ([]uint16, error) {
	if a == nil || a.Command.GetSipmReadout() == nil {
		return nil, nil
	}
	layout := a.Command.SipmReadout
	ids := make([]uint16, 0)
	for i, feb := range layout.Febs {
		if feb == nil || feb.FebId >= SipmFEBCount || (i > 0 && layout.Febs[i-1].FebId >= feb.FebId) {
			return nil, fmt.Errorf("expected unique ascending SiPM FEB IDs in 0–55 at entry %d", i)
		}
		base := uint16((feb.FebId + 1) * 1000)
		for mask := feb.ChannelMask; mask != 0; mask &= mask - 1 {
			ids = append(ids, base+uint16(bits.TrailingZeros64(mask)))
		}
	}
	a.mu.Lock()
	a.sipmReadout = proto.CloneOf(layout)
	a.mu.Unlock()
	return ids, nil
}
