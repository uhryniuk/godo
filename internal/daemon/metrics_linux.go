//go:build linux

package daemon

import (
	"os"
	"strconv"

	"github.com/uhryniuk/godo/internal/proto"
)

const clockTicksPerSecond = 100 // standard Linux CLK_TCK

// newOSSampler returns the /proc backend. The closure keeps the previous
// cumulative tick counts and is called only from the single sampling
// goroutine (#17).
func newOSSampler() procSampler {
	prev := map[int]float64{}
	return func(pids []int) (map[int]proto.JobMetric, error) {
		bodies := map[int]struct {
			statBody   string
			statusBody string
		}{}
		for _, pid := range pids {
			statBody, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
			if err != nil {
				continue
			}
			statusBody, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
			if err != nil {
				continue
			}
			bodies[pid] = struct {
				statBody   string
				statusBody string
			}{string(statBody), string(statusBody)}
		}
		res, next := procSampleLinux(prev, clockTicksPerSecond, bodies)
		for pid, t := range next {
			prev[pid] = t
		}
		return res, nil
	}
}
