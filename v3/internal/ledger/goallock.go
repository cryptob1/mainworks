package ledger

import (
	"context"
	"time"
)

// TryGoalLock claims the exclusive right to commission one approved goal for
// this project. Concurrent loops and restarted processes serialize on it, so
// one idle queue commissions a goal once. The lock is held on a dedicated
// connection, never blocks, and disappears when the process exits. A caller
// that holds it sees a consistent view: no other commissioning loop can plan
// or commit while it reads the queue and the goal list. It does not interact
// with the dispatch transaction lock. Release it with unlock; a lost process
// releases it through the closed connection.
func (s *Store) TryGoalLock(ctx context.Context) (unlock func(), ok bool, err error) {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	// If cancellation races the server's reply, the session can own a lock
	// we never saw. Finish this one nonblocking query and release the lock
	// before reporting cancellation. Never pool a session of uncertain state.
	claim, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var got bool
	if err = conn.QueryRow(claim, "SELECT pg_try_advisory_lock(hashtextextended($1,42))", s.project).Scan(&got); err != nil {
		conn.Hijack().Close(claim)
		return nil, false, err
	}
	if !got {
		conn.Release()
		return nil, false, ctx.Err()
	}
	unlock = func() {
		release, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(release, "SELECT pg_advisory_unlock(hashtextextended($1,42))", s.project); err != nil {
			conn.Hijack().Close(release)
			return
		}
		conn.Release()
	}
	if err := ctx.Err(); err != nil {
		unlock()
		return nil, false, err
	}
	return unlock, true, nil
}
