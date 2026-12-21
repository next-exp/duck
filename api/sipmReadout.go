package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"time"

	"github.com/go-sql-driver/mysql"
	duck "github.com/jmbenlloch/next_duck/pkg"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
)

const (
	sipmMappingSource = "channel-mapping"
	sipmSavedSource   = "saved-layout"
	sipmFileEnv       = "DUCK_SIPM_READOUT_FILE"
)

// Only the coordinator operator can set the path. Require an explicit ID
// even for FEB 0, so a missing field cannot silently select that board.
func savedSipmReadout(path string) (*pb.SipmReadout, error) {
	const limit = 16 << 10
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open saved SiPM layout")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return nil, errors.New("saved SiPM layout must be readable and at most 16 KiB")
	}
	var saved struct {
		Febs []struct {
			ID   *uint32 `json:"febId"`
			Mask string  `json:"channelMask"`
		} `json:"febs"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&saved) != nil || dec.Decode(new(any)) != io.EOF || saved.Febs == nil {
		return nil, errors.New("expected a single JSON object with a febs array")
	}
	layout := &pb.SipmReadout{}
	for _, feb := range saved.Febs {
		if feb.ID == nil {
			return nil, errors.New("missing febId")
		}
		layout.Febs = append(layout.Febs, &pb.SipmFeb{FebId: *feb.ID, ChannelMask: feb.Mask})
	}
	return canonicalSipmReadout(layout)
}

func canonicalSipmReadout(in *pb.SipmReadout) (*pb.SipmReadout, error) {
	if in == nil {
		return nil, nil
	}
	masks, err := duck.CompileSipmReadout(in)
	if err != nil {
		return nil, err
	}
	out := &pb.SipmReadout{}
	for _, feb := range masks.Febs {
		out.Febs = append(out.Febs, &pb.SipmFeb{FebId: feb.FebId, ChannelMask: fmt.Sprintf("%016X", feb.ChannelMask)})
	}
	return out, nil
}

// Only electronics-ordered SiPM output needs a fallback. Resolve once during
// reservation, before contacting workers. Retries reuse the frozen snapshot.
func freezeSipmReadout(ctx context.Context, run *pb.Acquisition, c duck.Configuration, request *pb.SipmReadout) error {
	if request != nil {
		run.SipmReadout = request
		run.SipmReadoutSource = routingRequest
		return nil
	}
	d := c.Decoder
	if !d.NoDB || !d.ReadSiPMs || !d.WriteData || !slices.ContainsFunc(c.GDCs, func(g duck.GDCConfiguration) bool { return g.Enabled && g.Decode }) {
		return nil
	}
	if path := os.Getenv(sipmFileEnv); path != "" {
		layout, err := savedSipmReadout(path)
		if err != nil {
			return conflict(fmt.Sprintf("invalid %s: %v", sipmFileEnv, err))
		}
		run.SipmReadout = layout
		run.SipmReadoutSource = sipmSavedSource
		return nil
	}
	if d.Host == "" || d.DBName == "" {
		return conflict("SiPM output requires an explicit readout, DUCK_SIPM_READOUT_FILE or a decoder mapping database")
	}
	const timeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cfg := mysql.NewConfig()
	cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(d.Host, "3306")
	cfg.User, cfg.Passwd, cfg.DBName = d.User, d.Passwd, d.DBName
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = timeout, timeout, timeout
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return conflict("invalid decoder mapping database configuration")
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	layout, err := readSipmMapping(ctx, db, run.RunNumber)
	if err != nil {
		return conflict(fmt.Sprintf("cannot determine SiPM readout for run %d: %v", run.RunNumber, err))
	}
	run.SipmReadout = layout
	run.SipmReadoutSource = sipmMappingSource
	return nil
}

// Start from active SiPM positions so an unassigned sensor fails validation
// even when a whole board is missing. Fetch at most one row over capacity.
const sipmMappingSQL = `
SELECT cp.SensorID, cm.ElecID
FROM ChannelPosition cp
LEFT JOIN ChannelMapping cm ON cm.SensorID=cp.SensorID
    AND cm.MinRun <= ? AND cm.MaxRun >= ?
WHERE cp.MinRun <= ? AND cp.MaxRun >= ? AND cp.Label LIKE BINARY 'SiPM%'
LIMIT 3585`

func readSipmMapping(ctx context.Context, db *sql.DB, run int32) (*pb.SipmReadout, error) {
	rows, err := db.QueryContext(ctx, sipmMappingSQL, run, run, run, run)
	if err != nil {
		return nil, errors.New("could not read ChannelPosition and ChannelMapping from the decoder database")
	}
	defer rows.Close()
	seen := map[uint16]bool{}
	var boards [duck.SipmFEBCount]uint64
	for rows.Next() {
		var sensor, electronics uint16
		if err := rows.Scan(&sensor, &electronics); err != nil {
			return nil, errors.New("invalid or missing SiPM sensor or electronics ID")
		}
		if seen[sensor] {
			return nil, fmt.Errorf("duplicate SiPM sensor ID %d", sensor)
		}
		seen[sensor] = true
		board, ch := int(electronics)/1000-1, electronics%1000
		if board < 0 || board >= len(boards) || ch >= 64 {
			return nil, fmt.Errorf("invalid SiPM electronics ID %d", electronics)
		}
		mask := uint64(1) << ch
		if boards[board]&mask != 0 {
			return nil, fmt.Errorf("duplicate SiPM electronics ID %d", electronics)
		}
		boards[board] |= mask
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("SiPM mapping query did not finish")
	}
	if len(seen) == 0 {
		return nil, errors.New("no SiPM mapping found")
	}
	layout := &pb.SipmReadout{}
	for id, mask := range boards {
		if mask == 0 {
			continue
		}
		if mask != ^uint64(0) {
			return nil, fmt.Errorf("SiPM FEB %d needs all 64 channels in the fallback mapping", id)
		}
		layout.Febs = append(layout.Febs, &pb.SipmFeb{FebId: uint32(id), ChannelMask: "FFFFFFFFFFFFFFFF"})
	}
	return layout, nil
}
