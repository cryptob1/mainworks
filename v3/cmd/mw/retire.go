package main

import (
	"errors"
	"strconv"
	"strings"

	"mainworks.local/v3/internal/ledger"
)

// retireCandidateUsage is the paused operator retirement of one held ordinary
// candidate obsoleted by verified Live replacement work, see docs/recovery.md.
// The replacements are comma-separated work IDs, named explicitly; nothing is
// inferred from a title, a base or the ledger alone.
const retireCandidateUsage = "mw retire-candidate HELD_ID EPOCH HEAD CANDIDATE REPLACEMENT_IDS MAIN_REVISION NOTE"

// retireCandidateArgs parses the exact operator inputs. The ledger checks
// every proof, including that each named replacement is verified Live on the
// given main revision; nothing here approves or retries the held submission.
func retireCandidateArgs(args []string) (ledger.RetiredCandidate, error) {
	if len(args) != 7 {
		return ledger.RetiredCandidate{}, errors.New(retireCandidateUsage)
	}
	var held, epoch int64
	var err error
	if held, err = strconv.ParseInt(args[0], 10, 64); err != nil {
		return ledger.RetiredCandidate{}, errors.New(retireCandidateUsage)
	}
	if epoch, err = strconv.ParseInt(args[1], 10, 64); err != nil {
		return ledger.RetiredCandidate{}, errors.New(retireCandidateUsage)
	}
	var replacements []int64
	for _, arg := range strings.Split(args[4], ",") {
		n, perr := strconv.ParseInt(arg, 10, 64)
		if perr != nil {
			return ledger.RetiredCandidate{}, errors.New(retireCandidateUsage)
		}
		replacements = append(replacements, n)
	}
	return ledger.RetiredCandidate{Held: held, Epoch: epoch, Head: args[2], Candidate: args[3], Replacements: replacements, Revision: args[5], Note: args[6]}, nil
}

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

// retireHelpUsage is the paused operator retirement of one work item an
// older engine planned from an exact standalone help flag, see
// docs/recovery.md.
const retireHelpUsage = "mw retire-help WORK_ID EPOCH -h|--help NOTE"

// retireHelpArgs parses the exact operator inputs. The ledger checks the
// recorded goal and every other proof; nothing here infers a goal.
func retireHelpArgs(args []string) (ledger.AccidentalHelp, error) {
	if len(args) != 4 || !ledger.HelpFlag(args[2]) {
		return ledger.AccidentalHelp{}, errors.New(retireHelpUsage)
	}
	var ids [2]int64
	for i, arg := range args[:2] {
		n, err := strconv.ParseInt(arg, 10, 64)
		if err != nil {
			return ledger.AccidentalHelp{}, errors.New(retireHelpUsage)
		}
		ids[i] = n
	}
	return ledger.AccidentalHelp{Work: ids[0], Epoch: ids[1], Flag: args[2], Note: args[3]}, nil
}
