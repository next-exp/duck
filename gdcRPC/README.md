# Global Data Concentrator (GDC)

The GDC is the second-stage data concentrator in the NEXT-100 DAQ system. It receives sub-events 
from multiple Local Data Concentrators (LDCs) via TCP, assembles complete detector events, and 
writes them to disk in either binary or HDF5 format with optional online decoding.

## Overview

Each GDC server receives events from all LDCs. For NEXT-100:
- **7 GDC servers** for the Energy Plane (PMTs)  
- **7 GDC servers** for the Tracking Plane (SiPMs)

Events are distributed to GDCs via round-robin from LDCs, so each GDC receives ~1/N of total events.

## Architecture

```
┌─────────────────────────────────────────────────────────────────┐
│                            GDC Server                           │
│                                                                 │
│  ┌──────────┐  ┌──────────┐  ┌──────────┐  ┌──────────┐       │
│  │  LDC 1   │  │  LDC 2   │  │  LDC 3   │  │  LDC N   │       │
│  │  (TCP)   │  │  (TCP)   │  │  (TCP)   │  │  (TCP)   │       │
│  └────┬─────┘  └────┬─────┘  └────┬─────┘  └────┬─────┘       │
│       │             │             │             │               │
│       v             v             v             v               │
│  ┌────────────────────────────────────────────────────┐        │
│  │          LDC Data Receiver (ldcData.go)            │        │
│  │  - Magic number validation                          │        │
│  │  - Event ID tracking (increment by nGDCs)          │        │
│  │  - Missing event detection                          │        │
│  └────────────────────┬───────────────────────────────┘        │
│                       │                                         │
│                       v                                         │
│  ┌────────────────────────────────────────────────────┐        │
│  │        Event Builder (processEvents.go)             │        │
│  │  - Collects data from all LDCs per event            │        │
│  │  - Assembles complete detector events               │        │
│  └────┬─────────────────────┬─────────────────────────┘        │
│       v                     v                                   │
│  ┌─────────┐    ┌─────────────────────────────────────┐        │
│  │ Binary  │    │  Shared decoder worker pool         │        │
│  │ writer  │    │  Output lookup by FPGA code         │        │
│  └────┬────┘    └───┬─────────────┬─────────────┬─────┘        │
│       v             v             v             v               │
│  ┌─────────┐    ┌────────┐    ┌────────┐    ┌────────┐         │
│  │ .rd     │    │ HDF5   │    │ HDF5   │    │ HDF5   │         │
│  │ (raw)   │    │ trg0   │    │ trg1   │    │ trg2   │         │
│  └─────────┘    └────────┘    └────────┘    └────────┘         │
│                                                                 │
│  ┌────────────────────────────────────────────────────┐        │
│  │       File Closer Coordinator (fileCloser.go)       │        │
│  │  - Waits for a write or error for each event        │        │
│  │  - Closes all active streams together              │        │
│  └────────────────────────────────────────────────────┘        │
└─────────────────────────────────────────────────────────────────┘
```

## Key Components

### LDC Data Reception (`ldcData.go`)

- **`handleConnection()`**: Handles TCP connection from LDC
- **`readLDCData()`**: Reads TCP data in chunks
- **`processData()`**: Assembles complete events with:
  - Magic number validation (lines 99-109)
  - Event ID tracking for detecting missing events (lines 127-137)
  - Expected event ID increments by `nGDCs` due to round-robin distribution (line 151)

### Event Processing (`processEvents.go`)

- **`readData()`**: Main event assembly and distribution
  - Starts binary writer if `writeOutputEnable` enabled
  - Starts HDF5 writers if `decoderConfig.WriteData` enabled
  - Launches decoder workers if `decode` enabled
- **`mountEvent()`**: Assembles complete events from LDC fragments

### Binary Writer (`binaryWriter.go`)

Writes raw event data in DATE-compatible format:

```go
// File naming: run_{run}.{host}.{experiment}.{subrun}.rd
// Example: run_12345.gdc1next.next100.0.rd
```

- Minimal CPU overhead
- Maximum throughput for raw data
- Suitable for offline processing

### HDF5 Writer with Decoder (`decoder.go`)

Online decoding and HDF5 writing:

#### Decoder Setup

On DEMO, HDDemo and NEXT100, `gdcs.decode` enables online decoding for a
worker. When enabled, the GDC passes `decoderParams` to `decoder_go` and
loads the decoder database for the current run before confirming readiness.
This also applies when `decoderParams.write_data=0` disables HDF5 output.
The DUCK configuration database and the decoder database serve separate purposes.

`decoderParams.no_db` is the decoder's HDF5 mapping and ordering flag.

| `no_db` | Channel selection and order | Sensor IDs in HDF5 |
|---|---|---|
| 0 | Use the run's electronics-to-sensor mapping and order by sensor ID | Mapped sensor IDs |
| 1 | Order channels by electronics ID, with fixed SiPM rows for the run | −1 (unassigned) |

Both modes require the run's `HuffmanCodesPmt` and `HuffmanCodesSipm`
tables for compressed data and `FecElecIDBase` for PMT and fiber electronics
IDs. The pinned decoder also queries `ChannelMapping` joined to
`ChannelPosition` in both modes. Keep all five tables readable. No
detector-specific environment setting is required. Changing `no_db`
can change the shape and order of waveform and trigger datasets.

Connection and lookup errors fail preparation.

#### SiPM readout and zero suppression

Every decoding GDC validates and confirms the run's `sipmReadout` selection.
When `no_db=1`, `read_sipms=1` and `write_data=1`, the worker fixes the
SiPM rows before reporting readiness. The same selection applies to every
trigger stream and file rotation. Sensor-ordered output keeps its database
ordering.

- A supplied FEB mask selects channels by bit, with bit 0 selecting channel
  0. Rows are sorted by electronics ID, `(febId + 1) * 1000 + channel`.
- An explicitly empty selection or all-zero masks disable SiPM rows.
- For standalone starts the coordinator checks [the saved layout](../rpc/README.md#standalone-starts)
  in `DUCK_SIPM_READOUT_FILE` first, then the run mapping if no file is configured.
  A GDC receiving no layout from a legacy coordinator uses its own run mapping.
  An empty mapping, repeated sensor IDs, invalid electronics IDs or fewer than
  64 channels on a mapped FEB fail preparation.

Suppressed channels are zero-filled. Even when the first event is fully
suppressed, the paired SiPM links provide the waveform length. The decoder
flags an incomplete link pair as an event error, and the GDC discards that
event and counts it. A waveform outside the selection, or an event missing
both SiPM data and the window header when rows are required, fails the write
and leaves the subrun incomplete.

After a test run with known events, check `gdc_decoder_error_count` and
read back `/Run/events` and the waveforms in each output file. GDC event
counts can include events that decoding discarded.

#### Per-run trigger routing

The shared decoder worker pool routes events using the four-bit FPGA trigger
code. Each decoding GDC confirms the run's destination table before readiness.
One HDF5 queue and writer opens for each populated stream when decoded output
is enabled. In this example the caller requests three independent streams.

```json
{
  "triggerRouting": {
    "trg0Codes": [3],
    "trg1Codes": [1],
    "trg2Codes": [9]
  }
}
```

A code 3 event in run 12345, subrun 0, on GDC 1 goes to
`run_12345_0000_ldc1_trg0.waveforms.h5`. Its `/Trigger/trigger` entry retains
the value 3. Empty lists disable their writers. Multiple codes can share a
writer if their waveforms have compatible dimensions. Every rotation reuses
the same routing.

When the caller omits `triggerRouting`, DUCK uses the saved decoder defaults.
With splitting off, every code goes to `trg0`. With splitting on, the two
configured codes go to `trg1` and `trg2`, respectively.

### File closure and recovery

For each admitted event the decoder or writer reports one terminal outcome.
At rotation and Stop the closer waits for those outcomes, then wakes all
writers, including those with no events. An unmapped code, incompatible
waveform geometry, write failure or drain timeout stops acquisition and
leaves that subrun's decoded outputs with a `.incomplete` suffix.

The GDC publishes each successfully closed HDF5 file using a same-directory
hard link, then removes the staging link. Use a filesystem that supports hard
links. Existing output and staging paths are protected against overwrite.
If the initial subrun admits no events at all, its unused staging files
are removed so preparation can be retried with the same run number.
Once any event is admitted, even empty streams are kept.
Investigate and preserve incomplete files before reusing a filename.

### I/O Operations (`io.go`)

- **`openFile()`**: Creates output file with proper naming
- **`writeBinaryData()`**: Writes bytes and records Prometheus metrics
- **`openDecodedWriter()`**: Opens HDF5 file for decoded data

## Data Format

### Incoming LDC Message Structure

```
┌────────────────────────────────────────────────────┐
│                   LDC Header                       │
│  - Magic number (validation)                       │
│  - Event ID                                        │
│  - Number of equipments                            │
│  - Data size per equipment                         │
├────────────────────────────────────────────────────┤
│          Equipment 1 Data                          │
├────────────────────────────────────────────────────┤
│          Equipment 2 Data                          │
├────────────────────────────────────────────────────┤
│                     ...                            │
└────────────────────────────────────────────────────┘
```

### GDC Event Header

```
┌────────────────────────────────────────────────────┐
│                   GDC Header                       │
│  - Magic number                                    │
│  - Event ID (from round-robin distribution)        │
│  - Trigger type (1 or 2)                           │
│  - Number of LDCs                                  │
│  - Total data size                                 │
│  - Timestamps                                      │
├────────────────────────────────────────────────────┤
│          LDC 1 Header + Data                       │
├────────────────────────────────────────────────────┤
│          LDC 2 Header + Data                       │
├────────────────────────────────────────────────────┤
│                     ...                            │
└────────────────────────────────────────────────────┘
```

### Output File Formats

#### Binary (.rd)

Raw event data in DATE-compatible format:
- No decoding overhead
- Maximum write speed
- Processed offline later

#### HDF5 (.h5)

Decoded waveforms with Blosc compression:
- PMT waveforms: Energy Plane signals
- SiPM waveforms: Tracking Plane signals
- Event metadata: Timestamps, trigger info
- ~80% compression ratio

## Error Handling

### Missing Events

Event ID tracking detects missing events:
- Expected ID = previous ID + nGDCs (due to round-robin)
- Missing events logged and reported
- Processing continues with next valid event

### Decoder Errors

A malformed event is counted as a decoder error and reported to the closer.
A routing or writer failure also stops the worker. Run statistics include
both event assembly and decoder errors. Prometheus retains separate counts.

## Configuration

Loaded from database via API server:

```yaml
writeOutputEnable: true          # Enable binary writing
decoder:
  writeData: true                # Enable HDF5 writing
  decode: true                   # Enable online decoding
  nWorkers: 10                   # Decoder workers across streams
  bufferSize: 1000               # Event buffer size
```

## Monitoring

- **Prometheus metrics**: 
  - Events received/built/written
  - Write throughput (MB/s)
  - Decoder performance
  - Error rates
- **Real-time status**: Via Centrifuge to GUI
- **Logging**: Structured logs with levels

## Testing

```bash
# Run all GDC tests
task gdcrpc:test:all

# Interactive shell with HDF5 support
task gdcrpc:shell

# Race detector
task gdcrpc:test:race

# Coverage report
task gdcrpc:test:coverage

# Benchmarks
task gdcrpc:test:bench
```

## Files

| File | Purpose |
|------|---------|
| `main.go` | Entry point, server initialization |
| `ldcData.go` | TCP connection handling from LDCs |
| `processEvents.go` | Event building and distribution |
| `binaryWriter.go` | Raw binary file writer |
| `decoder.go` | Online decoder integration |
| `decodedWriter.go` | HDF5 writer for decoded data |
| `fileCloser.go` | File closing coordination |
| `io.go` | File I/O operations |
| `monitor.go` | Prometheus metrics |

## Performance

- **Throughput**: Up to 125 MB/s per GDC
- **Event Rate**: Designed for >100 Hz
- **Latency**: Sub-second event building
- **Compression**: ~80% with Blosc (HDF5 mode)
- **Workers**: Configurable decoder worker pools

## Dependencies

- Go 1.24+
- HDF5 library (CGO)
- Blosc compression library
- [decoder_go](https://github.com/next-exp/decoder_go) - Event decoder
- ConnectRPC (for API communication)
- Prometheus client (for metrics)
- pkg/ packages (config, database, logging)

## Use Cases

### Binary Mode (Raw Data)

```bash
# Configuration
writeOutputEnable: true
decoder:
  writeData: false
  decode: false
```

Use when:
- Maximum throughput needed
- Offline processing planned
- Limited CPU resources

### HDF5 Mode (Decoded Waveforms)

```bash
# Configuration
writeOutputEnable: false
decoder:
  writeData: true
  decode: true
  nWorkers: 10
```

Use when:
- Real-time monitoring needed
- Quick analysis required
- Storage efficiency important
