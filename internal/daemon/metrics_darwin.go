//go:build darwin

package daemon

import (
	"os/exec"
	"strconv"
	"strings"

	"github.com/uhryniuk/godo/internal/proto"
)

// newOSSampler returns the macOS backend: one batched `ps` exec per
// tick (no /proc on darwin; a dead pid makes ps exit non-zero while
// still printing the rest, so output is parsed regardless).
func newOSSampler() procSampler {
	return func(pids []int) (map[int]proto.JobMetric, error) {
		parts := make([]string, len(pids))
		for i, p := range pids {
			parts[i] = strconv.Itoa(p)
		}
		out, _ := exec.Command("ps", "-o", "pid=,%cpu=,rss=", "-p", strings.Join(parts, ",")).Output()
		return psSample(string(out))
	}
}

// psSample parses `ps -o pid=,%cpu=,rss=` output.
func psSample(out string) (map[int]proto.JobMetric, error) {
	res := map[int]proto.JobMetric{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		cpu, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			continue
		}
		rss, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			continue
		}
		res[pid] = proto.JobMetric{CPUPercent: cpu, RSSKB: rss}
	}
	return res, nil
}
