package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"mainworks.local/v3/internal/ledger"
)

// findingsCommand hands late review findings to the next Builder and Code
// Reviewer requests of one work item. Output is private to the operator.
func findingsCommand(ctx context.Context, s *ledger.Store, out io.Writer, in io.Reader, args []string) error {
	usage := errors.New("mw findings add ID REVISION operator|lead FILE|- | findings list ID | findings verify ID RECEIPT")
	if len(args) < 2 {
		return usage
	}
	id, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil {
		return usage
	}
	switch {
	case args[0] == "add" && len(args) == 5:
		var data []byte
		if args[4] == "-" {
			data, err = io.ReadAll(io.LimitReader(in, ledger.FindingLimit+1))
		} else {
			data, err = os.ReadFile(args[4])
		}
		if err != nil {
			return err
		}
		f, err := s.AddFinding(ctx, id, args[2], args[3], string(data))
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Finding %d is recorded for work %d. It reaches the next Builder and Code Reviewer request. Check delivery with mw findings list %d.\n", f.ID, id, id)
		return nil
	case args[0] == "list" && len(args) == 2:
		list, err := s.Findings(ctx, id)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(list)
	case args[0] == "verify" && len(args) == 3:
		receipt, err := s.VerifyFindingsReceipt(ctx, id, args[2])
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(receipt)
	}
	return usage
}
