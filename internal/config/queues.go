package config

import "fmt"

// QueuesConfig holds the [queues.NAME] sections of config.toml (#64).
// A queue is a named concurrency domain: jobs submitted with
// --queue NAME (or a service spec's queue = "NAME") share the domain's
// max_parallel slots; the scheduler admits FIFO (priority escapes).
type QueuesConfig map[string]QueueConfig

// QueueConfig is one [queues.NAME] table.
type QueueConfig struct {
	// MaxParallel caps concurrently RUNNING jobs in the queue. A paused
	// (SIGSTOP) job still holds its slot. Values <= 0 resolve to 1 (a
	// queue exists because you want control; unlimited = don't queue).
	MaxParallel int `toml:"max_parallel"`
}

// ResolvedQueues is QueuesConfig with defaults applied.
type ResolvedQueues struct {
	// ByName maps queue name -> max_parallel (always >= 1).
	ByName map[string]int
}

// ResolveQueues validates definitions: empty name rejected, negative
// max_parallel rejected, zero max_parallel defaults to 1.
func ResolveQueues(q QueuesConfig) (ResolvedQueues, error) {
	r := ResolvedQueues{ByName: map[string]int{}}
	for name, qc := range q {
		if name == "" {
			return r, fmt.Errorf("queue name must not be empty")
		}
		if qc.MaxParallel < 0 {
			return r, fmt.Errorf("queue %q: max_parallel must be >= 0 (got %d)", name, qc.MaxParallel)
		}
		mp := qc.MaxParallel
		if mp == 0 {
			mp = 1
		}
		r.ByName[name] = mp
	}
	return r, nil
}

// Lookup returns the resolved max_parallel for a queue and whether the
// queue is defined at all.
func (r ResolvedQueues) Lookup(name string) (int, bool) {
	mp, ok := r.ByName[name]
	return mp, ok
}
