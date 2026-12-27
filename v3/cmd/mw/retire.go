package main

import (
	"errors"
	"strconv"

	"mainworks.local/v3/internal/ledger"
)

// retireFeedbackUsage is the paused operator retirement of an obsolete
// Doctor feedback item, see docs/recovery.md.
const retireFeedbackUsage = "mw retire-feedback FEEDBACK_ID EPOCH HEAD SOURCE_ID MAIN_REVISION NOTE"

// retireFeedbackArgs parses the exact operator inputs. The ledger checks
// every proof; nothing here infers a source or a revision.
func retireFeedbackArgs(args []string) (ledger.ObsoleteFeedback, error) {
	if len(args) != 6 {
		return ledger.ObsoleteFeedback{}, errors.New(retireFeedbackUsage)
	}
	var ids [3]int64
	for i, arg := range []string{args[0], args[1], args[3]} {
		n, err := strconv.ParseInt(arg, 10, 64)
		if err != nil {
			return ledger.ObsoleteFeedback{}, errors.New(retireFeedbackUsage)
		}
		ids[i] = n
	}
	return ledger.ObsoleteFeedback{Feedback: ids[0], Epoch: ids[1], Head: args[2], Source: ids[2], Revision: args[4], Note: args[5]}, nil
}
