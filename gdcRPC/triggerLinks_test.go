package main

import (
	"testing"

	duck "github.com/jmbenlloch/next_duck/pkg"
	worker "github.com/jmbenlloch/next_duck/rpc/control"
	decoder "github.com/next-exp/decoder_go/pkg"
	hdf5 "github.com/next-exp/hdf5-go"
	"github.com/stretchr/testify/require"
)

func TestTriggerLinksAcrossRotation(t *testing.T) {
	s := routingServer(t)
	cfg := decoder.GetConfiguration()
	cfg.ReadTrigger = true
	decoder.SetConfiguration(cfg)
	cmd := &worker.WorkerCommand{TriggerLinks: []*worker.TriggerLink{{Sum: true}, {Sum: true}, {HighGainMask: 1 << 8}, {Sum: true}}}
	require.NoError(t, configureTriggerLinks(s, &duck.WorkerAttempt{Command: cmd}))
	cmd.TriggerLinks[0].Sum = false
	dir := t.TempDir()
	for file := range 2 {
		w, drain := openStreams(t, s, dir, [16]int{}, file)
		e := sampleEvent(1, 1, 160)
		// Two PMT SUMs (one with a slot 11 row, one without), BF3 HG
		// slot 8 (wire 317 paired to 318) and BF4 SUM.
		e.PmtWaveforms = map[uint16][]int16{111: {1}, 200: {2}}
		e.FibersLG = map[uint16][]int16{316: {3}, 318: {4}, 422: {5}}
		words := make([]uint16, 17)
		words[10], words[11], words[12] = 1<<15|1, 1<<7, 1<<11
		decoder.ReadTriggerFEC(words, &e)
		w.fileCloser.EvtReceived <- 1
		require.True(t, routeEvent(s, w, 1, e, true))
		drain()
		require.NoError(t, s.ctx.Err())
		path, err := getDecodedOutputFilename(s, file, 0, dir)
		require.NoError(t, err)
		f, err := hdf5.OpenFile(path, hdf5.F_ACC_RDONLY)
		require.NoError(t, err)
		hits, _ := readH5Data[int16](t, f, "/Trigger/events")
		sums, dims := readH5Data[int16](t, f, "/Trigger/sum")
		require.NoError(t, f.Close())
		require.Equal(t, []uint{1, 4}, dims)
		require.Equal(t, []int16{1, 1, 0, 1}, sums)
		require.Equal(t, []int16{0, 0, 0, 1, 0}, hits)
	}
	require.NoError(t, configureTriggerLinks(s, nil))
	require.Nil(t, decoder.GetConfiguration().TriggerLinks)
}
