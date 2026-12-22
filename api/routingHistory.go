package main

import (
	"context"
	"encoding/json"
	"errors"

	"connectrpc.com/connect"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
)

// run_number is indexed and can be reused. Sort only that run's instances.
// timestamp() emits UTC RFC3339Nano. Removing the trailing Z keeps exact
// seconds before their fractional successors in lexicographic order.
const routingHistorySQL = `
SELECT instance, run_number,
       JSON_UNQUOTE(JSON_EXTRACT(record, '$.Run.phase')) AS phase,
       JSON_UNQUOTE(JSON_EXTRACT(record, '$.Run.created_at')) AS created,
       JSON_EXTRACT(record, '$.Run.trigger_routing'),
       COALESCE(JSON_UNQUOTE(JSON_EXTRACT(record, '$.Run.trigger_routing_source')), ''),
       JSON_EXTRACT(record, '$.Run.sipm_readout'),
       COALESCE(JSON_UNQUOTE(JSON_EXTRACT(record, '$.Run.sipm_readout_source')), ''),
       JSON_EXTRACT(record, '$.Run.trigger_links'),
       COALESCE(JSON_UNQUOTE(JSON_EXTRACT(record, '$.Run.trigger_links_source')), '')
FROM runInstances
WHERE run_number = ?
ORDER BY TRIM(TRAILING 'Z' FROM created) DESC, instance DESC
LIMIT 20`

func (s *DuckAPIServer) GetRunRoutingHistory(ctx context.Context, req *connect.Request[pb.GetRunRoutingHistoryRequest]) (*connect.Response[pb.GetRunRoutingHistoryResponse], error) {
	if req.Msg.RunNumber <= 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("run number must be positive"))
	}
	rows, err := s.historyDB.QueryContext(ctx, routingHistorySQL, req.Msg.RunNumber)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := &pb.GetRunRoutingHistoryResponse{}
	for rows.Next() {
		run := &pb.Acquisition{}
		var routing, readout, links []byte
		if err := rows.Scan(&run.RunInstanceId, &run.RunNumber, &run.Phase, &run.CreatedAt, &routing, &run.TriggerRoutingSource, &readout, &run.SipmReadoutSource, &links, &run.TriggerLinksSource); err != nil {
			return nil, err
		}
		// SQL NULL means a historical run predating trigger snapshots.
		if routing != nil {
			if err := json.Unmarshal(routing, &run.TriggerRouting); err != nil {
				return nil, err
			}
		}
		if readout != nil {
			if err := json.Unmarshal(readout, &run.SipmReadout); err != nil {
				return nil, err
			}
		}
		if links != nil {
			if err := json.Unmarshal(links, &run.TriggerLinks); err != nil {
				return nil, err
			}
		}
		result.Runs = append(result.Runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return connect.NewResponse(result), nil
}
