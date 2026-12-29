package runner

import (
	"encoding/json"
	"slices"
	"strconv"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// readFindingsAck reads the MW_LATE_FINDINGS_ACK file a launched request (or
// its trusted wrapper) writes after the findings reached its model request.
// It returns the dispositions, the IDs the request confirmed and whether
// the exact receipt issued for this request was acknowledged. An optional
// "delivered" list names the findings that actually reached the request;
// without it the receipt confirms every finding in the file. Anything else,
// including a forged or stale receipt, confirms nothing.
func readFindingsAck(path string, d ledger.FindingsDelivery) (map[int64]string, []int64, bool) {
	data, err := job.ReadRegular(path, 64<<10)
	if err != nil {
		return nil, nil, false
	}
	var ack struct {
		Receipt      string            `json:"receipt"`
		Delivered    *[]int64          `json:"delivered"`
		Dispositions map[string]string `json:"dispositions"`
	}
	if json.Unmarshal(data, &ack) != nil || ack.Receipt == "" || ack.Receipt != d.Receipt {
		return nil, nil, false
	}
	delivered := slices.Clone(d.IDs)
	if ack.Delivered != nil {
		delivered = nil
		for _, id := range d.IDs {
			if slices.Contains(*ack.Delivered, id) {
				delivered = append(delivered, id)
			}
		}
	}
	if len(delivered) == 0 {
		return nil, nil, false
	}
	out := map[int64]string{}
	for _, id := range delivered {
		if text := ledger.Disposition(ack.Dispositions[strconv.FormatInt(id, 10)]); text != "" {
			out[id] = text
		}
	}
	return out, delivered, true
}
