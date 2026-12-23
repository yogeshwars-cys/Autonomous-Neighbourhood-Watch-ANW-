//go:build !windows && !linux

package deploy

import "errors"

var errHost = errors.New("host metrics are only supported on Windows and Linux")

func cpuTimes() (idle, total uint64, err error) { return 0, 0, errHost }
func memUsed() (float64, error)                 { return 0, errHost }
func diskUsed(string) (float64, error)          { return 0, errHost }
