# Protocol Buffer Definitions (rpc/)

Protocol buffer service definitions for gRPC/ConnectRPC communication between components 
of the NEXT-100 DAQ system.

## Overview

The frontend uses `RunLifecycleV2` for acquisition and `DuckAPI` for configuration, process status and simulator controls.

## Services

### Worker and simulator services

The coordinator uses `LifecycleWorkerV2.Inspect`, `Prepare` and `Release` to manage each LDC and GDC. `RunControl` exposes worker diagnostics through `GetState`, `PingDevices` and `GetRunStatistics`. Device simulators provide their own `SimulatorControl` service.

### DuckAPI Service (Web API)

**File:** `proto/api/api.proto`

**Purpose:** HTTP/ConnectRPC API for web frontend communication.

**Methods:**

#### Run Control

| Method | Description |
|--------|-------------|
| `GetProcessStates` | Get states of all LDCs/GDCs |
| `RestartServices` | Restart selected services |

#### GDC Management

| Method | Description |
|--------|-------------|
| `CreateGDC` | Add new GDC configuration |
| `GetGDCs` | List all GDCs |
| `GetGDC` | Get single GDC details |
| `UpdateGDC` | Update GDC configuration |
| `DeleteGDC` | Remove GDC |

#### LDC Management

| Method | Description |
|--------|-------------|
| `CreateLDC` | Add new LDC configuration |
| `GetLDCs` | List all LDCs |
| `GetLDC` | Get single LDC details |
| `UpdateLDC` | Update LDC configuration |
| `DeleteLDC` | Remove LDC |

#### Equipment Management

| Method | Description |
|--------|-------------|
| `CreateEquipment` | Register new equipment |
| `GetEquipments` | List all equipment |
| `GetEquipment` | Get single equipment details |
| `UpdateEquipment` | Update equipment configuration |
| `DeleteEquipment` | Remove equipment |

#### Decoder Configuration

| Method | Description |
|--------|-------------|
| `GetDecoderConfiguration` | Get decoder settings |
| `UpdateDecoderConfiguration` | Update decoder settings |

#### Run Information

| Method | Description |
|--------|-------------|
| `GetRunNumber` | Get current run number |
| `CheckDisabled` | Check if system is in maintenance mode |

#### Authentication

| Method | Description |
|--------|-------------|
| `GetToken` | Generate JWT token for Centrifuge |

#### Test Devices

| Method | Description |
|--------|-------------|
| `StartTestDevices` | Start test data generation |
| `StopTestDevices` | Stop test data generation |
| `GetTestDevicesStates` | Get test device states |
| `GetTestDeviceStatistics` | Get test device statistics |
| `UpdateTestDevice` | Update test device parameters |

**Messages:**

```protobuf
message GDC {
    int32 id = 1;
    string host = 2;
    string ip = 3;
    int32 port = 4;
    int32 grpc_port = 5;
    int32 prometheus_port = 6;
    string data_path = 7;
    bool write_output_enable = 8;
    bool decode_enable = 9;
    bool write_data_enable = 10;
    bool enabled = 11;
}

message LDC {
    int32 id = 1;
    string host = 2;
    string ip = 3;
    int32 port = 4;
    int32 grpc_port = 5;
    int32 prometheus_port = 6;
    bool enabled = 7;
}

message Equipment {
    int32 id = 1;
    string type = 2;  // "energy" or "tracking"
    string device_ip = 3;
    string host_ip = 4;
    int32 host_port = 5;
    int32 ldc_id = 6;
    bool enabled = 7;
}
```

## Code Generation

Protocol buffer code is generated using [buf](https://buf.build/).

### Generate Go Code

```bash
# Install buf
go install github.com/bufbuild/buf/cmd/buf@latest

# Generate control service stubs
cd rpc/proto/control
buf generate

# Generate API service stubs (includes TypeScript)
cd ../api
buf generate
```

### Generate All

```bash
# Use project task
task gen:rpc  # Control service
task gen:api  # API service + TypeScript
task gen:all  # Everything
```

### Generated Files

**Control Service (`proto/control/`):**
- `control.pb.go` - Protocol buffer message definitions
- `control_connect.go` - ConnectRPC client/server stubs

**API Service (`proto/api/`):**
- `api.pb.go` - Protocol buffer message definitions
- `api_connect.go` - ConnectRPC Go client/server stubs
- `api_connect.ts` - TypeScript client stubs (for GUI)

## buf Configuration

### buf.yaml

```yaml
version: v1
breaking:
  use:
    - FILE
lint:
  use:
    - DEFAULT
```

### buf.gen.yaml (Control)

```yaml
version: v1
plugins:
  - plugin: go
    out: .
    opt:
      - paths=source_relative
  - plugin: connect-go
    out: .
    opt:
      - paths=source_relative
```

### buf.gen.yaml (API)

```yaml
version: v1
plugins:
  - plugin: go
    out: .
    opt:
      - paths=source_relative
  - plugin: connect-go
    out: .
    opt:
      - paths=source_relative
  - plugin: es
    out: ../../gui/src/generated
    opt:
      - target=ts
  - plugin: connect-es
    out: ../../gui/src/generated
    opt:
      - target=ts
```

## Usage Examples

### Starting and stopping from the frontend

```typescript
import { runLifecycle } from '@/api/client'

const idle = await runLifecycle.getRunControlState({})
const started = await runLifecycle.prepareRun({
  requestId: crypto.randomUUID(),
  expectedIdleRevision: idle.revision,
})

// After the operator sees this instance ready and selects Stop:
await runLifecycle.stopRunInstance({
  requestId: crypto.randomUUID(),
  expectedRunInstanceId: started.runInstanceId,
})
```

### Routing decoded output for a run

An external controller can supply `triggerRouting` when preparing a run. In this example the GDCs route calibration code 3 to `trg0` and physics codes 1 and 9 to `trg1` and `trg2`.

```typescript
const started = await runLifecycle.prepareRun({
  requestId: crypto.randomUUID(),
  expectedIdleRevision: idle.revision,
  triggerRouting: { trg0Codes: [3], trg1Codes: [1], trg2Codes: [9] },
})
```

- A nonempty list selects that file stream when decoded output is enabled. Multiple compatible raw codes can share a stream. Every assigned code must be unique and in 0–15. An explicit empty mapping is invalid.
- Omit `triggerRouting` to use the saved decoder settings. Unsplit defaults send all codes to `trg0`. Split defaults send the two configured codes to `trg1` and `trg2`.
- DUCK saves the effective mapping and `triggerRoutingSource` (`next-daq` for explicit routes, `database-defaults` for omitted routes) with the run instance. Reusing the request ID requires the original precondition and same explicit code sets or the same omission. A new mapping requires a new run.
- Upgrade decoding GDCs before the coordinator. They must confirm the assigned routing before DUCK reports readiness. Compare the returned acquisition mapping with the requested routes before calling `ClaimAcquisition` and starting hardware.
- `GetRunInstance({runInstanceId: started.runInstanceId})` retrieves the frozen routing after Stop. Older records can lack this information. Leave their routing unknown.

### Interpreting PMT and BF trigger hits

`PrepareRun` accepts four `triggerLinks` entries in trigger bitmap order.
Each entry covers 12 trigger slots. For example, this request selects BF
high gain on link 0 slots 8 and 9 and enables SUM on link 1.

```json
{
  "triggerLinks": [
    {"highGainMask": 768},
    {"sum": true},
    {},
    {}
  ]
}
```

The low 12 bits of register 0x15 select the BF gain for each slot.
`sum` is register 0x10 bit 15 on PMT or BF cards. When set, a slot 11 hit
marks the link in `/Trigger/sum` even without a waveform. All other hits
use the individual sensor mapping in `/Trigger/events`. File routing
remains independent of these settings.

A supplied list must contain exactly four entries. Use `{}` for an unused
link. An omitted or empty list selects the standalone defaults of BF low
gain and SUM off. The GDC log and run history warn that these assumptions
can misidentify hits. Older records have no link source.

DUCK stores the list and `triggerLinksSource` (`next-daq` or
`decoder-defaults`) with the instance and returns them in routing history.
Retries must preserve the same list, including its order. Each decoding GDC
must confirm explicit settings before handoff and use them for every file.

### Selecting SiPM channels for a run

Supply `sipmReadout` independently of `triggerRouting`. This example selects channels 0 and 63 of FEB 0 and all channels of FEB 2. Trigger routing uses the saved defaults.

```typescript
const started = await runLifecycle.prepareRun({
  requestId: crypto.randomUUID(),
  expectedIdleRevision: idle.revision,
  sipmReadout: {
    febs: [
      { febId: 0, channelMask: '8000000000000001' },
      { febId: 2, channelMask: 'FFFFFFFFFFFFFFFF' },
    ],
  },
})
```

- FEB IDs must be unique and in 0–55. Each mask contains exactly 16 hexadecimal digits, with channel 0 in the least significant bit. DUCK stores uppercase masks in ascending FEB order. A zero mask disables that FEB. An explicit `sipmReadout: { febs: [] }` selects no SiPM channels and skips mapping lookup.
- With `noDB`, `readSiPMs` and `writeData` enabled, a supplied layout fixes rows in ascending electronics ID order, computed as `(febId + 1) * 1000 + channel`. Suppressed rows contain zeros. Every decoding GDC confirms the reserved layout before readiness.
- `GetRunInstance` and `GetRunRoutingHistory` return the reserved `sipmReadout` and `sipmReadoutSource` (`next-daq` for explicitly supplied layouts). A retry must supply the same FEB masks or repeat the original omission.

#### Standalone starts

Omit `sipmReadout` for standalone unsuppressed SiPM output. Preparation succeeds without a channel mapping in `noDB` mode. Each HDF5 writer derives its electronics IDs from the first event and checks that subsequent events have the same IDs and sample count.

A zero-suppressed SiPM packet may omit any number of channels. Without an explicit layout, the writer rejects that event before appending it, even if it is the first event or has no hits. DUCK stops acquisition and keeps the current output under its `.incomplete` name. For zero-suppressed output, use a coordinated start with the FEB layout or select sensor ordering with a valid run mapping. Decoding without HDF5 output does not require the layout.

## Service Architecture

```
┌─────────────────┐
│   Web Frontend  │
│    (Vue.js)     │
└────────┬────────┘
         │ ConnectRPC (HTTP/2)
         │ DuckAPI and RunLifecycleV2
         │
┌────────▼────────┐
│   API Server    │
│    (api/)       │
└────┬─────┬──────┘
     │     │
     │     └─────────────┐
     │                   │
     │ LifecycleWorkerV2 │ LifecycleWorkerV2
     │                   │
┌────▼────┐        ┌────▼────┐
│   LDC   │        │   GDC   │
│ (ldc/)  │        │ (gdc/)  │
└─────────┘        └─────────┘
```

## Protocol Design Principles

1. **Backward Compatibility**: New fields can be added without breaking old clients
2. **Clear Naming**: Descriptive field and method names
3. **Error Handling**: Every response includes error field
4. **Pagination**: List methods support pagination (future)
5. **Validation**: Required fields marked clearly

## Testing

```bash
# Lint protobuf files
cd rpc/proto/control && buf lint
cd ../api && buf lint

# Format protobuf files
buf format -w

# Check breaking changes
buf breaking --against '.git#branch=main'
```

## Files

```
rpc/
├── proto/
│   ├── control/
│   │   ├── control.proto        # Diagnostics and simulator services
│   │   ├── lifecycle_worker.proto # Worker preparation and release
│   │   ├── control.pb.go        # Generated Go messages
│   │   ├── control_connect.go   # Generated ConnectRPC stubs
│   │   ├── buf.yaml             # buf configuration
│   │   └── buf.gen.yaml         # Code generation config
│   └── api/
│       ├── api.proto            # DuckAPI service definition
│       ├── lifecycle.proto      # RunLifecycleV2 definition
│       ├── api.pb.go            # Generated Go messages
│       ├── api_connect.go       # Generated ConnectRPC Go stubs
│       ├── buf.yaml             # buf configuration
│       └── buf.gen.yaml         # Code generation config
└── README.md
```

## Dependencies

- Go 1.24+
- `connectrpc.com/connect` - ConnectRPC for Go
- `google.golang.org/protobuf` - Protocol buffers for Go
- `buf` - Protocol buffer tooling
- TypeScript (for GUI):
  - `@connectrpc/connect`
  - `@connectrpc/connect-web`
  - `@bufbuild/protobuf`

## Related

- `api/` - Implements DuckAPI and RunLifecycleV2
- `ldcRPC/` - Implements LifecycleWorkerV2 and RunControl (LDC)
- `gdcRPC/` - Implements LifecycleWorkerV2 and RunControl (GDC)
- `gui/` - Uses the DuckAPI and RunLifecycleV2 TypeScript clients

## Versioned run control

Apply `database/migrations/20261201_run_lifecycle.sql` once during an idle
maintenance window. The fresh database schema includes it. Upgrade every LDC,
GDC and API process together before enabling coordinated acquisition in NEXT-DAQ.
The API serves Connect JSON under `/daq/apiService.RunLifecycleV2/`.
The worker service is `rpcControl.LifecycleWorkerV2`.

| Method | Input | Result |
| --- | --- | --- |
| GetRunControlState | Empty | Current instance, revision, allowed actions, stage observations and most recent operation |
| PrepareRun | New request UUID and displayed idle revision | Durable preparation operation and allocated run instance |
| ClaimAcquisition | New request UUID and verified ready instance UUID | Serialized external FPGA handoff, phase acquiring |
| StopRunInstance | New request UUID and displayed ready or acquiring instance UUID | Targeted stop operation |
| AbortPreparation | New request UUID and displayed preparing instance UUID | Targeted cleanup operation |
| GetOperation | Original request UUID | Recorded operation outcome |
| GetRunInstance | Run instance UUID | Original run, worker observations and final counter availability |
| GetRunRoutingHistory | Positive run number | Up to 20 newest matching instance IDs, run numbers, phases, creation times, trigger routes and SiPM layouts with their sources |

A fresh client first calls GetRunControlState with an empty message. An operator
can start from idle or stop or abort the displayed instance from any browser.
On a precondition conflict, refresh the snapshot and obtain a new operator
decision. Automated completion jobs always retain their original target.
Reuse a request ID and its identical input to resolve uncertain delivery.
A worker slot is specific to one process lifetime and acquisition. Release also
invalidates a pending start at that slot.

The API reconciles durable reservations after a restart. Readiness requires
all enabled workers to acknowledge the same configuration hash and instance
after their listeners, connections and configured writers initialize. On failure
or cancellation, the operation includes stage history and cleanup progress.
An unreachable worker can keep cleanup pending until ownership is established.
Final statistics carry an explicit availability flag if a process restarted.

The API checks active runs every 500 ms. A `GetRunControlState` request also
checks workers while the run is ready or acquiring. DUCK writes the MySQL
`runInstances.record` JSON immediately on phase changes, worker status or
readiness changes, and cleanup progress including final counters. If only
observation times change, it saves a heartbeat on the first check at least
30 seconds after the last write. The returned `updatedAt` and worker
`observedAt` timestamps reflect persisted observations. This interval does
not affect readiness checks, failure detection, or rate sampling.
