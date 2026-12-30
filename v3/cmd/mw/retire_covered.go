package main

import (
	"errors"
	"strconv"

	"mainworks.local/v3/internal/ledger"
)

// retireCoveredUsage is the paused operator retirement of ordinary parked
// rework without a current submission that live work covers, see
// docs/recovery.md. SCOPE is the exact confirmation from ledger.CoveredScope.
const retireCoveredUsage = "mw retire-covered WORK_ID EPOCH REPLACEMENT_ID MAIN_REVISION 'retire work WORK_ID epoch EPOCH as covered by work REPLACEMENT_ID' NOTE"

// retireCoveredArgs parses the exact operator inputs. The ledger checks
// every proof; nothing here infers an item, a replacement or a revision.
func retireCoveredArgs(args []string) (ledger.CoveredRework, error) {
	if len(args) != 6 {
		return ledger.CoveredRework{}, errors.New(retireCoveredUsage)
	}
	var ids [3]int64
	for i, arg := range args[:3] {
		n, err := strconv.ParseInt(arg, 10, 64)
		if err != nil {
			return ledger.CoveredRework{}, errors.New(retireCoveredUsage)
		}
		ids[i] = n
	}
	return ledger.CoveredRework{Work: ids[0], Epoch: ids[1], Replacement: ids[2], Revision: args[3], Scope: args[4], Note: args[5]}, nil
}
