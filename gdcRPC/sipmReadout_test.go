package main

import (
	"context"
	"testing"

	duck "github.com/jmbenlloch/next_duck/pkg"
	worker "github.com/jmbenlloch/next_duck/rpc/control"
	decoder "github.com/next-exp/decoder_go/pkg"
	hdf5 "github.com/next-exp/hdf5-go"
	"github.com/stretchr/testify/require"
)

func sipmAttempt(febs ...*worker.SipmFeb) *duck.WorkerAttempt {
	return &duck.WorkerAttempt{Command: &worker.WorkerCommand{
		SipmReadout: &worker.SipmReadout{Febs: febs},
	}}
}

func TestConfigureSipmReadout(t *testing.T) {
	previous := decoder.GetConfiguration()
	t.Cleanup(func() { decoder.SetConfiguration(previous) })
	for _, tc := range []struct {
		name string
		cfg  decoder.Configuration
		want []uint16
	}{
		{"electronics order", decoder.Configuration{NoDB: true, ReadSiPMs: true, WriteData: true}, []uint16{1001, 2000, 2063}},
		{"sensor order", decoder.Configuration{ReadSiPMs: true, WriteData: true}, nil},
		{"SiPM decoding disabled", decoder.Configuration{NoDB: true, WriteData: true}, nil},
		{"output disabled", decoder.Configuration{NoDB: true, ReadSiPMs: true}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder.SetConfiguration(tc.cfg)
			attempt := sipmAttempt(&worker.SipmFeb{FebId: 0, ChannelMask: 2},
				&worker.SipmFeb{FebId: 1, ChannelMask: 1<<63 | 1})
			require.NoError(t, configureSipmReadout(attempt))
			require.Equal(t, tc.want, decoder.GetConfiguration().SipmElectronicsIDs)
			// All decoding workers validate the command before reporting ready.
			bad := sipmAttempt(&worker.SipmFeb{FebId: 56})
			require.ErrorContains(t, configureSipmReadout(bad), "invalid SiPM readout")
		})
	}
}

func TestSipmReadoutOmittedAndExplicitNoneAreDistinct(t *testing.T) {
	previous := decoder.GetConfiguration()
	t.Cleanup(func() { decoder.SetConfiguration(previous) })
	decoder.SetConfiguration(decoder.Configuration{NoDB: true, ReadSiPMs: true, WriteData: true})
	require.NoError(t, configureSipmReadout(sipmAttempt(&worker.SipmFeb{ChannelMask: 1})))
	require.NoError(t, configureSipmReadout(nil))
	require.Nil(t, decoder.GetConfiguration().SipmElectronicsIDs)
	require.NoError(t, configureSipmReadout(sipmAttempt()))
	require.Equal(t, []uint16{}, decoder.GetConfiguration().SipmElectronicsIDs)
}

func suppressedSiPMEvent(t *testing.T, id int) decoder.EventType {
	t.Helper()
	// A complete pair carrying an empty FEB still reports the SiPM window.
	empty := sampleEvent(id, 1, 160)
	empty.SipmWaveforms = make(map[uint16][]int16)
	header := decoder.EventFormat{FecID: 2, FWVersion: 10, NumberOfChannels: 1, TriggerType: 1,
		ZeroSuppression: true, BufferSamples: 160, BufferSamples2: 160}
	links := make(map[uint16][]uint16)
	decoder.ReadSipmFEC([]uint16{2, 0xffff}, &header, &decoder.EventHeaderStruct{}, &empty, links)
	header.FecID = 3
	decoder.ReadSipmFEC([]uint16{0xffff}, &header, &decoder.EventHeaderStruct{}, &empty, links)
	require.False(t, empty.Error)
	return empty
}

func TestStandaloneNoDBSiPMWriter(t *testing.T) {
	for _, tc := range []struct {
		name string
		zs   bool
	}{
		{"unsuppressed", false},
		{"followed by zero suppression", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := routingServer(t)
			cfg := decoder.GetConfiguration()
			cfg.ReadSiPMs = true
			decoder.SetConfiguration(cfg)
			require.NoError(t, configureSipmReadout(nil))
			dir := t.TempDir()
			w, drain := openStreams(t, s, dir, [16]int{}, 0)
			for id := 1; id <= 2; id++ {
				event := sampleEvent(id, 1, 160)
				event.SipmWaveforms = map[uint16][]int16{13036: {int16(id), 2, 3, 4}}
				w.fileCloser.EvtReceived <- id
				require.True(t, routeEvent(s, w, id, event, true))
			}
			if tc.zs {
				w.fileCloser.EvtReceived <- 3
				require.True(t, routeEvent(s, w, 3, suppressedSiPMEvent(t, 3), true))
			}
			drain()
			path, err := getDecodedOutputFilename(s, 0, 0, dir)
			require.NoError(t, err)
			if tc.zs {
				require.ErrorIs(t, s.ctx.Err(), context.Canceled)
				require.True(t, w.fileCloser.incomplete.Load())
				require.NoFileExists(t, path)
				path += ".incomplete"
			} else {
				require.NoError(t, s.ctx.Err())
				require.NoFileExists(t, path+".incomplete")
			}
			f, err := hdf5.OpenFile(path, hdf5.F_ACC_RDONLY)
			require.NoError(t, err)
			defer f.Close()
			rows, _ := readH5Data[[2]int32](t, f, "/Sensors/DataSiPM")
			require.Equal(t, [][2]int32{{13036, -1}}, rows)
			samples, dims := readH5Data[int16](t, f, "/RD/sipmrwf")
			require.Equal(t, []uint{2, 1, 4}, dims)
			require.Equal(t, []int16{1, 2, 3, 4, 2, 2, 3, 4}, samples)
		})
	}
}

func TestSipmReadoutPreservesSparseRowsAcrossRotation(t *testing.T) {
	s := routingServer(t)
	cfg := decoder.GetConfiguration()
	cfg.ReadSiPMs = true
	decoder.SetConfiguration(cfg)
	require.NoError(t, configureSipmReadout(sipmAttempt(&worker.SipmFeb{ChannelMask: 5})))
	dir := t.TempDir()
	for file := range 2 {
		w, drain := openStreams(t, s, dir, [16]int{}, file)
		empty := suppressedSiPMEvent(t, 1)
		high, low := sampleEvent(2, 1, 160), sampleEvent(3, 1, 160)
		high.SipmWaveforms = map[uint16][]int16{1002: {1, 2, 3, 4}}
		low.SipmWaveforms = map[uint16][]int16{1000: {5, 6, 7, 8}}
		for i, event := range []decoder.EventType{empty, high, low} {
			w.fileCloser.EvtReceived <- i + 1
			require.True(t, routeEvent(s, w, i+1, event, true))
		}
		drain()
		require.NoError(t, s.ctx.Err())
		path, err := getDecodedOutputFilename(s, file, 0, dir)
		require.NoError(t, err)
		f, err := hdf5.OpenFile(path, hdf5.F_ACC_RDONLY)
		require.NoError(t, err)
		rows, _ := readH5Data[[2]int32](t, f, "/Sensors/DataSiPM")
		require.Equal(t, [][2]int32{{1000, -1}, {1002, -1}}, rows)
		waves, dims := readH5Data[int16](t, f, "/RD/sipmrwf")
		require.Equal(t, []uint{3, 2, 4}, dims)
		require.Equal(t, []int16{
			0, 0, 0, 0, 0, 0, 0, 0,
			0, 0, 0, 0, 1, 2, 3, 4,
			5, 6, 7, 8, 0, 0, 0, 0,
		}, waves)
		require.NoError(t, f.Close())
	}
}

func TestSipmReadoutRejectsMissingHeaderAndUnexpectedChannel(t *testing.T) {
	for _, tc := range []struct {
		name  string
		waves map[uint16][]int16
	}{
		{"missing window", nil},
		{"unexpected channel", map[uint16][]int16{1002: {1, 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := routingServer(t)
			cfg := decoder.GetConfiguration()
			cfg.ReadSiPMs = true
			decoder.SetConfiguration(cfg)
			require.NoError(t, configureSipmReadout(sipmAttempt(&worker.SipmFeb{ChannelMask: 1})))
			dir := t.TempDir()
			w, drain := openStreams(t, s, dir, [16]int{}, 0)
			event := sampleEvent(1, 1, 80)
			event.SipmWaveforms = tc.waves
			w.fileCloser.EvtReceived <- 1
			require.True(t, routeEvent(s, w, 1, event, true))
			drain()
			require.ErrorIs(t, s.ctx.Err(), context.Canceled)
			path, err := getDecodedOutputFilename(s, 0, 0, dir)
			require.NoError(t, err)
			require.NoFileExists(t, path)
			require.FileExists(t, path+".incomplete")
		})
	}
}
