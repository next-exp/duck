package duck

import (
	"errors"
	"fmt"
	"slices"

	pb "github.com/jmbenlloch/next_duck/rpc/api"
)

// DefaultTriggerRouting translates the legacy decoder settings into an explicit
// snapshot. A single unsplit writer previously accepted every four-bit code.
func (d DecoderConfiguration) DefaultTriggerRouting() *pb.TriggerRouting {
	if d.SplitTrigger {
		return &pb.TriggerRouting{Trg1Codes: []uint32{uint32(d.TrgCode1)}, Trg2Codes: []uint32{uint32(d.TrgCode2)}}
	}
	return &pb.TriggerRouting{Trg0Codes: []uint32{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}}
}

// CompileTriggerRouting produces the table sent to GDCs, indexed by FPGA code.
func CompileTriggerRouting(r *pb.TriggerRouting) ([]int32, error) {
	table := make([]int32, 16)
	for i := range table {
		table[i] = -1
	}
	assigned := false
	for stream, codes := range [][]uint32{r.GetTrg0Codes(), r.GetTrg1Codes(), r.GetTrg2Codes()} {
		for _, code := range codes {
			if code >= 16 {
				return nil, fmt.Errorf("trigger code %d outside 0–15", code)
			}
			if table[code] != -1 {
				return nil, fmt.Errorf("trigger code %d assigned more than once", code)
			}
			table[code] = int32(stream)
			assigned = true
		}
	}
	if !assigned {
		return nil, errors.New("trigger routing must assign at least one code")
	}
	return table, nil
}

// TriggerDestinations is called by the decoder before acknowledging readiness.
// Older coordinators and standalone workers have no routing in their command.
func (a *WorkerAttempt) TriggerDestinations(c Configuration) ([16]int, error) {
	var table [16]int
	var wire []int32
	if a != nil {
		wire = a.Command.GetTriggerDestinations()
	}
	if len(wire) == 0 {
		var err error
		wire, err = CompileTriggerRouting(c.Decoder.DefaultTriggerRouting())
		if err != nil {
			return table, err
		}
	}
	if len(wire) != len(table) {
		return table, fmt.Errorf("expected 16 trigger destinations, got %d", len(wire))
	}
	assigned := false
	for i, d := range wire {
		if d < -1 || d > 2 {
			return table, fmt.Errorf("invalid output stream %d for trigger code %d", d, i)
		}
		table[i] = int(d)
		assigned = assigned || d >= 0
	}
	if !assigned {
		return table, errors.New("no assigned trigger destination")
	}
	if a != nil {
		a.mu.Lock()
		a.destinations = slices.Clone(wire)
		a.mu.Unlock()
	}
	return table, nil
}
