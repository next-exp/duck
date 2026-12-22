package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	duck "github.com/jmbenlloch/next_duck/pkg"
	decoder "github.com/next-exp/decoder_go/pkg"
)

type DecoderLogger struct {
	logger duck.DuckLogger
}

func (l DecoderLogger) Info(message string, module string) {
	l.logger.Slog.Info(message)
	//fmt.Println(message)
}

func (l DecoderLogger) Error(message string) {
	l.logger.NonStoppingError(message)
	//fmt.Println(message)
}

func parseDecoderConfiguration(s *server) (decoder.Configuration, error) {
	decoderConfigDB, ok := s.getContext().Value("decoderConfig").(duck.DecoderConfiguration)
	if !ok {
		message := fmt.Errorf("error getting decoder configuration from context")
		s.logger.Slog.Error(message.Error())
		return decoder.Configuration{}, message
	}
	configuration := decoder.Configuration{}
	configuration.MaxEvents = 1000000000
	configuration.Verbosity = 1
	configuration.ExtTrigger = decoderConfigDB.ExtTrigger
	configuration.TrgCode1 = decoderConfigDB.TrgCode1
	configuration.TrgCode2 = decoderConfigDB.TrgCode2
	configuration.ReadPMTs = decoderConfigDB.ReadPMTs
	configuration.ReadSiPMs = decoderConfigDB.ReadSiPMs
	configuration.ReadTrigger = decoderConfigDB.ReadTrigger
	configuration.ReadFibers = decoderConfigDB.ReadFibers
	configuration.SplitTrg = decoderConfigDB.SplitTrigger
	configuration.NoDB = decoderConfigDB.NoDB
	configuration.Discard = decoderConfigDB.Discard
	configuration.Skip = 0
	configuration.Host = decoderConfigDB.Host
	configuration.User = decoderConfigDB.User
	configuration.Passwd = decoderConfigDB.Passwd
	configuration.DBName = decoderConfigDB.DBName
	configuration.NumWorkers = 1
	configuration.WriteData = decoderConfigDB.WriteData
	configuration.Parallel = false
	configuration.UseBlosc = decoderConfigDB.UseBlosc
	configuration.CompressionLevel = decoderConfigDB.CompressionLevel

	// Parse blosc algorithm
	var compressionAlgorithm decoder.BloscAlgorithm
	if err := compressionAlgorithm.UnmarshalJSON([]byte(`"` + decoderConfigDB.BloscAlgorithm + `"`)); err != nil && configuration.UseBlosc {
		return configuration, err
	}
	configuration.BloscAlgorithm = compressionAlgorithm

	// Normalize the shuffle spellings present in older database configurations.
	shuffle := decoderConfigDB.BitShuffle
	switch shuffle {
	case "bitshuffle", "true":
		shuffle = "bit-shuffle"
	case "shuffle":
		shuffle = "byte-shuffle"
	case "none", "false":
		shuffle = "no-shuffle"
	}
	var bitShuffle decoder.BloscShuffle
	if err := bitShuffle.UnmarshalJSON([]byte(`"` + shuffle + `"`)); err != nil && configuration.UseBlosc {
		return configuration, err
	}
	configuration.BloscShuffle = bitShuffle
	return configuration, nil
}

func setupDecoder(s *server, runNumber int) error {
	decoderLogger := DecoderLogger{
		logger: s.logger,
	}
	decoder.SetLogger(decoderLogger)

	configuration, err := parseDecoderConfiguration(s)
	if err != nil {
		message := fmt.Errorf("error parsing decoder configuration: %w", err)
		s.logger.Slog.Error(message.Error())
		return message
	}
	decoder.SetConfiguration(configuration)

	// NoDB selects HDF5 channel ordering in decoder_go. Decoding always
	// needs the current run's FEC electronics bases and Huffman tables.
	dbConn, err := decoder.ConnectToDatabase(configuration.User, configuration.Passwd, configuration.Host, configuration.DBName)
	if err != nil {
		message := fmt.Errorf("error connection to database: %w", err)
		s.logger.Slog.Error(message.Error())
		return message
	}
	defer dbConn.Close()
	if err := decoder.LoadDatabase(dbConn, runNumber); err != nil {
		return err
	}
	attempt := duck.Attempt(s.getContext())
	if err := configureSipmReadout(attempt); err != nil {
		return err
	}
	return configureTriggerLinks(s, attempt)
}

func configureTriggerLinks(s *server, attempt *duck.WorkerAttempt) error {
	links, err := attempt.AcceptTriggerLinks()
	if err != nil {
		return err
	}
	cfg := decoder.GetConfiguration()
	cfg.TriggerLinks = nil
	if len(links) == 0 {
		if cfg.ReadTrigger && cfg.WriteData {
			s.logger.Slog.Warn("No trigger link settings supplied. Assuming BF low gain and SUM off. High-gain and SUM hits may be misidentified.")
		}
	} else {
		cfg.TriggerLinks = make(map[uint16]decoder.TriggerLinkConfig, len(links))
		for i, link := range links {
			cfg.TriggerLinks[uint16(i)] = decoder.TriggerLinkConfig{Sum: link.Sum, HighGainMask: uint16(link.HighGainMask)}
		}
	}
	decoder.SetConfiguration(cfg)
	return nil
}

func configureSipmReadout(attempt *duck.WorkerAttempt) error {
	// Every decoding GDC must validate and echo the run's selection, even
	// when its writer uses sensor ordering or decoded output is disabled.
	ids, err := attempt.SipmReadout()
	if err != nil {
		return fmt.Errorf("invalid SiPM readout: %w", err)
	}
	cfg := decoder.GetConfiguration()
	if !cfg.NoDB || !cfg.ReadSiPMs || !cfg.WriteData {
		return nil
	}
	// nil lets each standalone writer learn the order from unsuppressed
	// data. An explicit empty selection disables all SiPM rows.
	cfg.SipmElectronicsIDs, err = decoder.ResolveSipmElectronicsIDs(ids)
	if err != nil {
		return fmt.Errorf("resolving SiPM electronics IDs: %w", err)
	}
	decoder.SetConfiguration(cfg)
	return nil
}

func decodeEvent(s *server, eventID int, eventData []byte, w WriterChannels, decoderConfig duck.DecoderConfiguration) {
	start := time.Now()
	// Until the writer accepts this event, the decoder owns error accounting.
	queued := false
	defer func() {
		if r := recover(); r != nil {
			s.logger.NonStoppingError(fmt.Sprintf("decoder recovered from panic on event %d: %v", eventID, r))
			s.metrics.evtDecoderErrorCounter.Inc()
		}
		if decoderConfig.WriteData && !queued {
			w.fileCloser.finish(eventID, false)
		}
	}()

	header, payload, err := decoder.ReadEvent(eventData)
	if err != nil {
		s.logger.Slog.Error(fmt.Sprintf("error reading event header: %v", err))
		s.metrics.evtDecoderErrorCounter.Inc()
		return
	}
	event, err := decoder.ReadGDC(payload, header)
	if err != nil {
		s.logger.Slog.Error(fmt.Sprintf("error reading GDC data: %v", err))
		s.metrics.evtDecoderErrorCounter.Inc()
		return
	}
	if event.Error || event.EventID == 0 {
		s.logger.NonStoppingError(fmt.Sprintf("discarding event %d, it has errors", event.EventID))
		s.metrics.evtDecoderErrorCounter.Inc()
		return
	}
	queued = routeEvent(s, w, eventID, event, decoderConfig.WriteData)
	s.metrics.decodeTimeHistogram.Observe(float64(time.Since(start).Milliseconds()))
}

func routeEvent(s *server, w WriterChannels, eventID int, event decoder.EventType, write bool) bool {
	code := event.TriggerType
	if int(code) >= len(w.destinations) || w.destinations[code] < 0 {
		if write {
			w.fileCloser.incomplete.Store(true)
		}
		s.metrics.evtDecoderErrorCounter.Inc()
		s.stopOnLocalError(fmt.Sprintf("event %d has unmapped trigger code %d", eventID, code))
		return false
	}
	stream := TriggerType(w.destinations[code])
	label := stream.String()
	s.metrics.evtsPerTriggerTypeCounter.WithLabelValues(label).Inc()
	if !write {
		return false
	}
	backlog := s.metrics.evtsWaitingForHdf5WriterCounter.WithLabelValues(label)
	backlog.Inc()
	select {
	case w.decoded[stream] <- DecodedWriterEvent{DuckEventID: eventID, decodedEvt: event}:
		return true
	case <-w.fileCloser.CloseFiles:
		backlog.Dec()
		return false
	}
}

// Write to an incomplete name until every event has a terminal outcome and
// HDF5 closes successfully. The disk exchanger only picks up complete names.
func openDecodedWriter(fname string) (*decoder.Writer, error) {
	if err := os.MkdirAll(filepath.Dir(fname), 0755); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(fname); err == nil {
		return nil, fmt.Errorf("output already exists: %s", fname)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	partial := fname + ".incomplete"
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, errors.Join(err, os.Remove(partial))
	}
	writer, err := decoder.NewWriter(partial)
	if err != nil {
		return nil, errors.Join(err, os.Remove(partial))
	}
	return writer, nil
}

func decodedWriter(s *server, writerCh <-chan DecodedWriterEvent, closer FileCloserChannels,
	filenumber int, trigger TriggerType, path string, ready chan<- error) {
	fname, err := getDecodedOutputFilename(s, filenumber, int(trigger), path)
	if err != nil {
		closer.incomplete.Store(true)
		ready <- err
		return
	}
	writer, err := openDecodedWriter(fname)
	if err != nil {
		closer.incomplete.Store(true)
		ready <- fmt.Errorf("opening writer for %s: %w", fname, err)
		return
	}

	open := s.metrics.h5FilesOpenedCounter.WithLabelValues(trigger.String())
	backlog := s.metrics.evtsWaitingForHdf5WriterCounter.WithLabelValues(trigger.String())
	open.Inc()
	defer open.Dec()
	ready <- nil
	failed := false
	for {
		select {
		case <-closer.CloseFiles:
			if err := writer.Close(); err != nil {
				s.stopOnLocalError(fmt.Sprintf("closing %s: %v", writer.Filename, err))
			} else if filenumber == 0 && !closer.admitted.Load() {
				// Preparation can be abandoned and retried with the same run
				// number. Only discard files when no stream admitted any event.
				if err := os.Remove(writer.Filename); err != nil {
					s.stopOnLocalError(fmt.Sprintf("removing unused output %s: %v", writer.Filename, err))
				}
			} else if !closer.incomplete.Load() {
				// Publish without overwriting another run's output.
				if err := os.Link(writer.Filename, fname); err != nil {
					s.stopOnLocalError(fmt.Sprintf("publishing %s: %v", fname, err))
				} else if err := os.Remove(writer.Filename); err != nil {
					s.stopOnLocalError(fmt.Sprintf("removing staging link %s: %v", writer.Filename, err))
				}
			}
			return
		case data := <-writerCh:
			backlog.Dec()
			// A failed writer must still drain jobs already in flight.
			if failed {
				s.metrics.evtDecoderErrorCounter.Inc()
				closer.finish(data.DuckEventID, false)
				continue
			}
			start := time.Now()
			if err := writeDecodedEvent(writer, &data.decodedEvt); err != nil {
				failed = true
				closer.incomplete.Store(true)
				s.metrics.evtDecoderErrorCounter.Inc()
				s.stopOnLocalError(fmt.Sprintf("writing %s event %d (code %d): %v", fname, data.DuckEventID, data.decodedEvt.TriggerType, err))
				closer.finish(data.DuckEventID, false)
				continue
			}
			closer.finish(data.DuckEventID, true)
			s.metrics.h5WriteTimeHistogram.Observe(float64(time.Since(start).Milliseconds()))
		}
	}
}

func writeDecodedEvent(writer *decoder.Writer, event *decoder.EventType) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("HDF5 writer panic: %v", r)
		}
	}()
	return writer.WriteEvent(event)
}

func launchDecoderWorkers(s *server, workers int, jobsCh chan DecoderJob, launch func(func())) {
	for i := 0; i < workers; i++ {
		launch(func() {
			message := fmt.Sprintf("Starting decoder worker %d", i)
			s.logger.Slog.Debug(message)
			for {
				select {
				case job, ok := <-jobsCh:
					if !ok {
						message := fmt.Sprintf("Stopping decoder worker %d", i)
						s.logger.Slog.Debug(message)
						return
					}
					decodeEvent(s, job.DuckEventID, job.Data, job.WritersCh, job.DecoderConfig)
				}
			}
		})
	}
}
