package repository

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// Store six numbers and an optional ACK flag instead of a per-request JSON
// object. The output phase follows from the total and cannot drift.
func encodeUsageTiming(t *service.UsageTiming) pq.Int64Array {
	if t == nil {
		return nil
	}
	receive, first := int64(-1), int64(-1)
	if t.ReceiveMs != nil {
		receive = *t.ReceiveMs
	}
	if t.FirstMs != nil {
		first = *t.FirstMs
	}
	v := pq.Int64Array{t.ReceivedAt.UnixMilli(), receive, t.PrepareMs, t.SendMs, first, t.TotalMs}
	// Existing six-element rows retain the original local-write semantics.
	if t.SendConfirmed {
		v = append(v, 1)
	}
	return v
}

func decodeUsageTiming(v pq.Int64Array) *service.UsageTiming {
	if len(v) != 6 && len(v) != 7 {
		return nil
	}
	t := &service.UsageTiming{
		ReceivedAt: time.UnixMilli(v[0]).UTC(), PrepareMs: v[2],
		SendMs: v[3], TotalMs: v[5], SendConfirmed: len(v) == 7 && v[6] == 1,
	}
	// The sentinel is not a duration. WS totals deliberately exclude upload.
	var receive int64
	if v[1] >= 0 {
		receive = v[1]
		t.ReceiveMs = &receive
	}
	if v[4] >= 0 {
		first, output := v[4], v[5]-receive-v[2]-v[3]-v[4]
		t.FirstMs, t.OutputMs = &first, &output
	}
	return t
}
