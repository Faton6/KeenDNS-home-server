package bridge

// Статусы сервисов и дисков lab-bridge — порт SERVICES/services_status/
// disk_status из lab_bridge.py.

import (
	"math"
	"syscall"
)

// serviceUnits — SERVICES из lab_bridge.py (порядок как в Python).
var serviceUnits = []string{
	"hermes-gateway.service",
	"omniroute.service",
	"homeapp.service",
	"home-service.service",
	"weekbackup-web.service",
	"weekbackup-local.service",
	"weekbackup-cloud.service",
	"weekbackup-local.timer",
	"weekbackup-cloud.timer",
	"tg-shell.service",
	"xray.service",
	"xray-lan-guard.service",
}

// defaultDiskPaths — DISK_PATHS из lab_bridge.py.
var defaultDiskPaths = []string{"/", "/media/debian/service_disk", "/mnt/backup-hdd"}

// serviceRow — элемент /services/status: {**show(unit), "name": unit}.
type serviceRow struct {
	unitState
	Name string `json:"name"`
}

type servicesResponse struct {
	Services []serviceRow `json:"services"`
}

// servicesStatus — services_status(): show() по каждому юниту SERVICES.
func (s *Server) servicesStatus() (servicesResponse, error) {
	rows := make([]serviceRow, 0, len(serviceUnits))
	for _, unit := range serviceUnits {
		state, err := s.show(unit)
		if err != nil {
			return servicesResponse{}, err
		}
		rows = append(rows, serviceRow{unitState: state, Name: unit})
	}
	return servicesResponse{Services: rows}, nil
}

type diskOK struct {
	Path        string `json:"path"`
	Total       uint64 `json:"total"`
	Free        uint64 `json:"free"`
	UsedPercent int64  `json:"used_percent"`
	OK          bool   `json:"ok"`
}

type diskFail struct {
	Path string `json:"path"`
	OK   bool   `json:"ok"`
}

type diskResponse struct {
	Disks []any `json:"disks"`
}

// diskStatus — disk_status(): shutil.disk_usage (statvfs) по DISK_PATHS:
// total = f_blocks*f_frsize, free = f_bavail*f_frsize,
// used_percent = round(100*used/total) (округление к чётному, как round() в
// Python); ошибка statfs → {"path": ..., "ok": false}.
func (s *Server) diskStatus() diskResponse {
	disks := make([]any, 0, len(s.diskPaths))
	for _, path := range s.diskPaths {
		var st syscall.Statfs_t
		if err := syscall.Statfs(path, &st); err != nil {
			disks = append(disks, diskFail{Path: path, OK: false})
			continue
		}
		frsize := uint64(st.Frsize)
		total := st.Blocks * frsize
		free := st.Bavail * frsize
		used := (st.Blocks - st.Bfree) * frsize
		entry := diskOK{Path: path, Total: total, Free: free, OK: true}
		if total > 0 {
			entry.UsedPercent = int64(math.RoundToEven(100 * float64(used) / float64(total)))
		}
		disks = append(disks, entry)
	}
	return diskResponse{Disks: disks}
}
