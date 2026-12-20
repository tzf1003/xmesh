// Package filelimit parses the per-file size shared by config and the SaaS wire protocol.
package filelimit

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var fileSizePattern = regexp.MustCompile(`^([0-9]+)([KMGT]iB|B)?$`)

// Parse returns the per-file byte limit. Zero explicitly means unlimited.
func Parse(s string) (int64, error) {
	if s == "" {
		s = "1GiB"
	}
	if s == "unlimited" {
		return 0, nil
	}
	m := fileSizePattern.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("文件大小无效")
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	shift := uint(0)
	if m[2] != "" && m[2] != "B" {
		shift = uint(strings.Index("KMGT", m[2][:1])+1) * 10
	}
	if err != nil || n == 0 || n > uint64(math.MaxInt64)>>shift {
		return 0, fmt.Errorf("文件大小必须为正数，且不超过 int64 字节范围")
	}
	return int64(n << shift), nil
}
