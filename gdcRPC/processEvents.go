package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	duck "github.com/jmbenlloch/next_duck/pkg"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/exp/maps"
)

func countEnabledLDCs(ldcs []duck.LDCConfiguration) int {
	nLDCs := 0
	for _, ldc := range ldcs {
		// If all equipments in the LDC are disabled, no data will be sent from that LDC
		nEnabledEquipments := 0
		for _, eq := range ldc.Equipments {
			if eq.Enabled {
				nEnabledEquipments++
			}
		}

		if ldc.Enabled && nEnabledEquipments > 0 {
			nLDCs++
		}
	}
	return nLDCs
}

type WriterChannels struct {
	binaryEvtCh   chan []byte
	decodedTrg1Ch chan DecodedWriterEvent
	decodedTrg2Ch chan DecodedWriterEvent
	fileCloser    FileCloserChannels
}

func readData(s *server, dataChannel chan LDCData, gdcID int, ldcs []duck.LDCConfiguration, path string) {
	// Map: EventID -> ldcID -> Data
	eventData := make(map[int]map[int][]byte)

	writeOutputEnable, _ := s.getContext().Value("writeOutput").(bool)
	decode, _ := s.getContext().Value("decode").(bool)
	writerChSize, _ := s.getContext().Value("writerChBufferSize").(int)
	decoderChSize, _ := s.getContext().Value("decoderChBufferSize").(int)
	nDecoderWorkers, _ := s.getContext().Value("decoderWorkers").(int)
	fileCloserTimeout := 300 * time.Second // Set in DB?
	maxFilesize, ok := s.getContext().Value("maxFilesize").(int)
	if !ok {
		message := fmt.Errorf("error getting max filesize from context")
		s.logger.Slog.Error(message.Error())
		return
	}
	decoderConfig, ok := s.getContext().Value("decoderConfig").(duck.DecoderConfiguration)
	if !ok {
		message := fmt.Errorf("error getting decoder configuration from context")
		s.logger.Slog.Error(message.Error())
	}
	gdcConfiguration, ok := s.getContext().Value("gdcConfiguration").(*duck.GDCConfiguration)
	if !ok {
		message := fmt.Errorf("error getting gdc configuration from context")
		s.logger.Slog.Error(message.Error())
	}

	if !decode {
		decoderConfig.WriteData = false
	}
	bytesInFile := 0
	subRun := 0
	s.metrics.subRunCounter.Set(float64(subRun))
	nLDCs := countEnabledLDCs(ldcs)

	// metrics
	metricsChBufferSize, ok := s.getContext().Value("metricsChBufferSize").(int)
	if !ok {
		message := fmt.Errorf("error getting metrics channel buffer size from context")
		s.logger.Slog.Error(message.Error())
		return
	}
	var tasks sync.WaitGroup
	defer tasks.Wait()
	launch := func(f func()) { tasks.Add(1); go func() { defer tasks.Done(); f() }() }
	// Capture the subrun and its channels for the whole lifetime of each writer.
	openWriters := func(file int) (WriterChannels, chan error, int) {
		w := WriterChannels{binaryEvtCh: make(chan []byte, writerChSize), decodedTrg1Ch: make(chan DecodedWriterEvent, writerChSize), decodedTrg2Ch: make(chan DecodedWriterEvent, writerChSize), fileCloser: createFileCloserChannels(writerChSize)}
		ready := make(chan error, 3)
		count := 0
		if writeOutputEnable {
			count++
			s.metrics.filesOpenedCounter.Inc()
			s.logger.OutputFile(gdcConfiguration.Name, file)
			launch(func() { binaryWriter(s, w.binaryEvtCh, file, path, ready) })
		}
		if decoderConfig.WriteData {
			s.logger.OutputFile(gdcConfiguration.Name, file)
			launch(func() { fileCloser(s, w.fileCloser, file, fileCloserTimeout) })
			openDecoded := func(trigger TriggerType, ch chan DecodedWriterEvent) {
				count++
				s.metrics.h5FilesOpenedCounter.With(prometheus.Labels{"trigger": trigger.String()}).Inc()
				launch(func() {
					decodedWriter(s, ch, w.fileCloser.EvtWritten, w.fileCloser.CloseFiles, file, trigger, path, ready)
				})
			}
			if decoderConfig.SplitTrigger {
				openDecoded(Trg1, w.decodedTrg1Ch)
				openDecoded(Trg2, w.decodedTrg2Ch)
			} else {
				openDecoded(Trg0, w.decodedTrg1Ch)
			}
		}
		return w, ready, count
	}
	closeWriters := func(w WriterChannels) {
		close(w.binaryEvtCh)
		if decoderConfig.WriteData {
			w.fileCloser.DataEnd <- true
		}
	}
	awaitWriters := func(opened chan error, count int) {
		for i := 0; i < count; i++ {
			if err := <-opened; err != nil {
				s.stopOnLocalError(err.Error())
			}
		}
	}
	writerChannels, opened, expected := openWriters(subRun)
	decoderJobsCh := make(chan DecoderJob, decoderChSize)
	if decode {
		launchDecoderWorkers(s, nDecoderWorkers, decoderJobsCh, launch)
	}

	metrics := make(chan int, metricsChBufferSize)
	defer close(metrics)
	launch(func() {
		duck.ProcessMetrics(metrics, s.logger, s.metrics.eventCounter, s.metrics.sizeCounter, context.WithoutCancel(s.getContext()), duck.RealTicker{})
	})

	awaitWriters(opened, expected)
	if s.getContext().Err() == nil {
		attempt := duck.Attempt(s.getContext())
		if writeOutputEnable {
			attempt.Confirm(duck.GDCBinaryWriter)
		}
		if decoderConfig.WriteData {
			attempt.Confirm(duck.GDCDecodedWriters)
		}
	}
	s.markReady()
	evtCount := 0
	for {
		select {
		case <-s.getContext().Done():
			message := fmt.Sprintf("Stopping reading data in GDC %d", gdcID)
			s.logger.Slog.Info(message)
			// Close decoder jobs channel, waiting for the workers to exhaust remaining events
			close(decoderJobsCh)
			closeWriters(writerChannels)
			return
		case ldcData := <-dataChannel:
			mountEvent(s, &eventData, &ldcData, writerChannels, &bytesInFile, gdcID, nLDCs, metrics, decoderConfig, decoderJobsCh)
			if bytesInFile > maxFilesize {
				//fmt.Printf("bytesInFile: %d, maxFileSize: %d\n", bytesInFile, maxFilesize)
				subRun++
				s.metrics.subRunCounter.Set(float64(subRun))
				closeWriters(writerChannels)
				writerChannels, opened, expected = openWriters(subRun)
				awaitWriters(opened, expected)
				bytesInFile = 0
			}
			evtCount++
		}
	}
}

func mountEvent(s *server, eventData *map[int]map[int][]byte, ldcData *LDCData, writerChs WriterChannels,
	bytesInFile *int, gdcID int, nLDCs int, metrics chan int, decoderConfig duck.DecoderConfiguration,
	decoderJobsCh chan DecoderJob) {
	runNumber, _ := s.getContext().Value("runNumber").(int)
	writeOutputEnable, _ := s.getContext().Value("writeOutput").(bool)
	decode, _ := s.getContext().Value("decode").(bool)
	decoderConfig, ok := s.getContext().Value("decoderConfig").(duck.DecoderConfiguration)
	if !ok {
		message := fmt.Errorf("error getting decoder configuration from context")
		s.logger.Slog.Error(message.Error())
	}

	if _, exists := (*eventData)[ldcData.EventID]; !exists {
		(*eventData)[ldcData.EventID] = make(map[int][]byte)
		s.metrics.incompleteEventsCounter.Inc()
	}
	(*eventData)[ldcData.EventID][ldcData.ldcID] = ldcData.Data

	// Check whether we have data from all equipments
	nLDCsFound := len(maps.Keys((*eventData)[ldcData.EventID]))

	if nLDCsFound == nLDCs {
		gdcData := addGDCHeader((*eventData)[ldcData.EventID], ldcData.EventID, gdcID, runNumber)
		*bytesInFile += len(gdcData)

		if writeOutputEnable {
			select {
			case writerChs.binaryEvtCh <- gdcData:
			case <-s.getContext().Done():
				return
			}
			s.metrics.evtsWaitingBinaryWriterCounter.Set(float64(len(writerChs.binaryEvtCh)))
		}

		if decode {
			s.metrics.evtsWaitingDecodeCounter.Set(float64(len(decoderJobsCh)))
			job := DecoderJob{
				DuckEventID:   ldcData.EventID,
				Data:          gdcData,
				WritersCh:     writerChs,
				DecoderConfig: decoderConfig,
			}
			select {
			case decoderJobsCh <- job:
			case <-s.getContext().Done():
				return
			}
		}
		if decode && decoderConfig.WriteData {
			writerChs.fileCloser.EvtReceived <- ldcData.EventID
		}

		metrics <- len(gdcData)

		delete(*eventData, ldcData.EventID)
		s.metrics.incompleteEventsCounter.Dec()
	}
}

func signalWriter(ch []chan<- error, err error) {
	if len(ch) > 0 {
		ch[0] <- err
	}
}
