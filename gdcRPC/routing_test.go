package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	duck "github.com/jmbenlloch/next_duck/pkg"
	decoder "github.com/next-exp/decoder_go/pkg"
	hdf5 "github.com/next-exp/hdf5-go"
	"github.com/stretchr/testify/require"
)

func routingServer(t *testing.T) *server {
	t.Helper()
	s := createTestServerForDecoder(t)
	s.runActiveCond = sync.NewCond(&sync.Mutex{})
	prev := decoder.GetConfiguration()
	decoder.SetConfiguration(decoder.Configuration{NoDB: true, WriteData: true, CompressionLevel: 4})
	t.Cleanup(func() {
		s.cancelCtx()
		decoder.SetConfiguration(prev)
	})
	return s
}

func openStreams(t *testing.T, s *server, dir string, table [16]int, file int) (WriterChannels, func()) {
	t.Helper()
	var wg sync.WaitGroup
	w := WriterChannels{destinations: &table}
	ready := make(chan error, 3)
	n := w.openDecoded(s, file, dir, 2, 5*time.Second, ready, func(f func()) {
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	})
	for range n {
		select {
		case err := <-ready:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("writer failed to report readiness")
		}
	}
	return w, func() {
		close(w.fileCloser.EvtReceived)
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("writers failed to drain")
		}
	}
}

func sampleEvent(id int, code uint16, length int) decoder.EventType {
	samples := make([]int16, length)
	for i := range samples {
		samples[i] = int16(id*100 + i)
	}
	return decoder.EventType{RunNumber: 123, EventID: uint32(id), TriggerType: code,
		PmtWaveforms: map[uint16][]int16{100: samples}, Baselines: map[uint16]uint16{100: 1000},
		SipmWaveforms: map[uint16][]int16{1000: samples[:length/40]}}
}

func readH5Data[T any](t *testing.T, f *hdf5.File, name string) ([]T, []uint) {
	t.Helper()
	d, err := f.OpenDataset(name)
	require.NoError(t, err)
	defer func() { require.NoError(t, d.Close()) }()
	space := d.Space()
	defer space.Close()
	dims, _, err := space.SimpleExtentDims()
	require.NoError(t, err)
	n := uint(1)
	for _, dim := range dims {
		n *= dim
	}
	result := make([]T, n)
	if n > 0 {
		require.NoError(t, d.Read(&result))
	}
	return result, dims
}

func TestRoutingWritersAllStreamSubsets(t *testing.T) {
	s := routingServer(t)
	for mask := 1; mask < 8; mask++ {
		t.Run(fmt.Sprintf("%03b", mask), func(t *testing.T) {
			dir := t.TempDir()
			var table [16]int
			for i := range table {
				table[i] = -1
			}
			for stream, code := range []int{3, 1, 9} {
				if mask&(1<<stream) != 0 {
					table[code] = stream
				}
			}
			for file := 0; file < 2; file++ {
				w, drain := openStreams(t, s, dir, table, file)
				wantCodes := [3][]int32{}
				wantSamples := [3][]int16{}
				for i, code := range []uint16{3, 1, 9, 3, 9} {
					stream := table[code]
					// Leave stream 0 empty after rotation.
					if stream < 0 || (file == 1 && stream == 0) {
						continue
					}
					id := file*5 + i + 1
					event := sampleEvent(id, code, 80+stream*40)
					w.fileCloser.EvtReceived <- id
					require.True(t, routeEvent(s, w, id, event, true))
					wantCodes[stream] = append(wantCodes[stream], int32(code))
					wantSamples[stream] = append(wantSamples[stream], event.PmtWaveforms[100]...)
				}
				drain()
				require.NoError(t, s.ctx.Err())
				for i, ch := range w.decoded {
					path, err := getDecodedOutputFilename(s, file, i, dir)
					require.NoError(t, err)
					if mask&(1<<i) == 0 {
						require.Nil(t, ch)
						require.NoFileExists(t, path)
						continue
					}
					require.NotNil(t, ch)
					require.NoFileExists(t, path+".incomplete")
					f, err := hdf5.OpenFile(path, hdf5.F_ACC_RDONLY)
					require.NoError(t, err)
					got, _ := readH5Data[int32](t, f, "/Trigger/trigger")
					require.Equal(t, len(wantCodes[i]), len(got))
					if len(got) > 0 {
						require.Equal(t, wantCodes[i], got)
						samples, dims := readH5Data[int16](t, f, "/RD/pmtrwf")
						require.Equal(t, []uint{uint(len(got)), 1, uint(80 + 40*i)}, dims)
						require.Equal(t, wantSamples[i], samples)
					}
					require.NoError(t, f.Close())
				}
			}
		})
	}
}

func TestRoutingGeometryMismatchAbortsWriter(t *testing.T) {
	s := routingServer(t)
	dir := t.TempDir()
	w, drain := openStreams(t, s, dir, [16]int{}, 0)
	for i, code := range []uint16{1, 9, 1, 9} {
		id := i + 1
		w.fileCloser.EvtReceived <- id
		require.True(t, routeEvent(s, w, id, sampleEvent(id, code, 80+80*(i%2)), true))
	}
	drain()
	require.ErrorIs(t, s.ctx.Err(), context.Canceled)
	require.True(t, w.fileCloser.incomplete.Load())
	stats, err := s.GetRunStatistics(context.Background(), nil)
	require.NoError(t, err)
	require.Equal(t, int64(3), stats.Msg.Errors)
	name, err := getDecodedOutputFilename(s, 0, 0, dir)
	require.NoError(t, err)
	require.NoFileExists(t, name)
	f, err := hdf5.OpenFile(name+".incomplete", hdf5.F_ACC_RDONLY)
	require.NoError(t, err)
	defer f.Close()
	got, _ := readH5Data[int32](t, f, "/Trigger/trigger")
	require.Equal(t, []int32{1}, got)
}

func TestUnmappedTriggerCodeStopsAcquisition(t *testing.T) {
	for _, code := range []uint16{4, 16} {
		s := routingServer(t)
		table := [16]int{4: -1}
		w := WriterChannels{destinations: &table, fileCloser: createFileCloserChannels(1)}
		require.False(t, routeEvent(s, w, 5, sampleEvent(5, code, 80), true))
		require.ErrorIs(t, s.ctx.Err(), context.Canceled)
		require.True(t, w.fileCloser.incomplete.Load())
		stats, err := s.GetRunStatistics(context.Background(), nil)
		require.NoError(t, err)
		require.Equal(t, int64(1), stats.Msg.Errors)
	}
}

func TestOpenDecodedWriterPreservesExistingOutput(t *testing.T) {
	target := filepath.Join(t.TempDir(), "existing.waveforms.h5")
	for _, name := range []string{target + ".incomplete", target} {
		require.NoError(t, os.WriteFile(name, []byte("existing"), 0600))
		_, err := openDecodedWriter(target)
		require.Error(t, err)
		data, err := os.ReadFile(name)
		require.NoError(t, err)
		require.Equal(t, "existing", string(data))
	}
}

func TestRoutingWithoutOutputCountsByStream(t *testing.T) {
	s := routingServer(t)
	table := [16]int{3: 1, 1: 1, 9: 2}
	w := WriterChannels{destinations: &table}
	for i, code := range []uint16{3, 1, 9} {
		routeEvent(s, w, i+1, sampleEvent(i+1, code, 80), false)
	}
	for i, want := range []int64{0, 2, 1} {
		got, err := duck.GetPrometheusGaugeValue(s.metrics.evtsPerTriggerTypeCounter.WithLabelValues(TriggerType(i).String()))
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

// Reproduce the raw codes from run 16271 LDC2 with shorter synthetic windows.
func TestRoutingRun16271SeparateStreams(t *testing.T) {
	s := routingServer(t)
	dir := t.TempDir()
	table, err := (*duck.WorkerAttempt)(nil).TriggerDestinations(duck.Configuration{
		Decoder: duck.DecoderConfiguration{SplitTrigger: true, TrgCode1: 1, TrgCode2: 9},
	})
	require.NoError(t, err)
	w, drain := openStreams(t, s, dir, table, 0)
	expected := map[int][]int16{}
	for i, code := range []uint16{1, 9, 1, 1, 9, 9, 9, 9} {
		id := i + 1
		stream := table[code]
		event := sampleEvent(id, code, stream*80)
		w.fileCloser.EvtReceived <- id
		require.True(t, routeEvent(s, w, id, event, true))
		expected[stream] = append(expected[stream], event.PmtWaveforms[100]...)
	}
	drain()
	require.NoError(t, s.ctx.Err())
	for stream, ids := range map[int][]int32{1: {1, 3, 4}, 2: {2, 5, 6, 7, 8}} {
		name, err := getDecodedOutputFilename(s, 0, stream, dir)
		require.NoError(t, err)
		f, err := hdf5.OpenFile(name, hdf5.F_ACC_RDONLY)
		require.NoError(t, err)
		events, _ := readH5Data[struct {
			ID        int32
			Timestamp uint64
		}](t, f, "/Run/events")
		require.Len(t, events, len(ids))
		for i, id := range ids {
			require.Equal(t, id, events[i].ID)
		}
		samples, dims := readH5Data[int16](t, f, "/RD/pmtrwf")
		require.Equal(t, []uint{uint(len(ids)), 1, uint(stream * 80)}, dims)
		require.Equal(t, expected[stream], samples)
		_, dims = readH5Data[int16](t, f, "/RD/sipmrwf")
		require.Equal(t, []uint{uint(len(ids)), 1, uint(stream * 2)}, dims)
		require.NoError(t, f.Close())
	}
}

func TestRoutingTimeoutClosesAllThreeWriters(t *testing.T) {
	s := routingServer(t)
	dir := t.TempDir()
	table := [16]int{1: 1, 9: 2}
	w := WriterChannels{destinations: &table}
	var wg sync.WaitGroup
	ready := make(chan error, 3)
	n := w.openDecoded(s, 0, dir, 1, 20*time.Millisecond, ready, func(f func()) {
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	})
	require.Equal(t, 3, n)
	for range n {
		require.NoError(t, <-ready)
	}
	w.fileCloser.EvtReceived <- 7
	close(w.fileCloser.EvtReceived)
	drained := make(chan struct{})
	go func() { wg.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("writer still waiting after timeout")
	}
	require.True(t, w.fileCloser.incomplete.Load())
	require.ErrorIs(t, s.ctx.Err(), context.Canceled)
	for stream := range w.decoded {
		path, err := getDecodedOutputFilename(s, 0, stream, dir)
		require.NoError(t, err)
		require.NoFileExists(t, path)
		require.FileExists(t, path+".incomplete")
	}
}

func TestRoutingPreparationRetryWithoutEvents(t *testing.T) {
	s := routingServer(t)
	dir := t.TempDir()
	table := [16]int{1: 1, 9: 2}
	_, abandon := openStreams(t, s, dir, table, 0)
	abandon()
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, files)

	w, drain := openStreams(t, s, dir, table, 0)
	w.fileCloser.EvtReceived <- 1
	require.True(t, routeEvent(s, w, 1, sampleEvent(1, 9, 80), true))
	drain()
	require.NoError(t, s.ctx.Err())
	for stream := range w.decoded {
		path, err := getDecodedOutputFilename(s, 0, stream, dir)
		require.NoError(t, err)
		require.FileExists(t, path)
		require.NoFileExists(t, path+".incomplete")
	}
}
