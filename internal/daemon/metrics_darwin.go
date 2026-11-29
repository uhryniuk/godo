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
