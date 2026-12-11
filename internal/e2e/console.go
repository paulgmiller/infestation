package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/paulgmiller/infestation/internal/consoleprobe"
	"github.com/paulgmiller/infestation/internal/fsutil"
	"golang.org/x/sys/unix"
)

const consoleReadLimit = 256 * 1024

type peerReport struct {
	Source     string `json:"source"`
	Target     string `json:"target"`
	SQL        bool   `json:"sql"`
	Kubernetes bool   `json:"kubernetes"`
}

type consoleReport struct {
	Version int          `json:"version"`
	Peers   []peerReport `json:"peers"`
}

func readConsole(root *os.Root, path string) (string, error) {
	expected, err := root.Lstat(path)
	if err != nil {
		return "", err
	}
	if !expected.Mode().IsRegular() || expected.Mode().Perm()&0077 != 0 {
		return "", fmt.Errorf("expected a private regular console log")
	}
	f, err := root.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(expected, info) || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", fmt.Errorf("expected a private regular console log")
	}
	offset := max(int64(0), info.Size()-consoleReadLimit)
	raw, err := io.ReadAll(io.NewSectionReader(f, offset, consoleReadLimit))
	if err != nil {
		return "", err
	}
	contents := string(raw)
	if offset > 0 {
		var previous [1]byte
		if _, err := f.ReadAt(previous[:], offset-1); err != nil {
			return "", err
		}
		if previous[0] != '\n' {
			_, contents, _ = strings.Cut(contents, "\n")
		}
	}
	return contents, nil
}

func parseConsole(contents, runID, source string, peers []string) []peerReport {
	latest := make(map[string]peerReport)
	for {
		line, rest, complete := strings.Cut(contents, "\n")
		if !complete {
			break
		}
		contents = rest
		fields := strings.Split(strings.TrimSuffix(line, "\r"), " ")
		if len(fields) != 6 || fields[0] != consoleprobe.Prefix || fields[1] != runID || fields[2] != source || fields[3] == source || !slices.Contains(peers, fields[3]) {
			continue
		}
		if (fields[4] != "ok" && fields[4] != "fail") || (fields[5] != "ok" && fields[5] != "fail") {
			continue
		}
		latest[fields[3]] = peerReport{Source: source, Target: fields[3], SQL: fields[4] == "ok", Kubernetes: fields[5] == "ok"}
	}
	reports := make([]peerReport, 0, len(peers))
	for _, peer := range peers {
		if report, ok := latest[peer]; ok {
			reports = append(reports, report)
		}
	}
	return reports
}

func collectConsoleProbes(root *os.Root, group, runID string) (consoleReport, bool, error) {
	nodes := []string{group + "-0", group + "-1", group + "-2"}
	report := consoleReport{Version: 1, Peers: []peerReport{}}
	for _, node := range nodes {
		contents, err := readConsole(root, filepath.Join(group, node, "console.log"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return report, false, fmt.Errorf("cannot read private QEMU console for %s", node)
		}
		report.Peers = append(report.Peers, parseConsole(contents, runID, node, nodes)...)
	}
	ready := len(report.Peers) == 6
	for _, peer := range report.Peers {
		ready = ready && peer.SQL && peer.Kubernetes
	}
	return report, ready, nil
}

func waitConsoleProbes(ctx context.Context, state, group, runID string, out io.Writer) (result error) {
	root, err := os.OpenRoot(state)
	if err != nil {
		return fmt.Errorf("cannot read the private E2E state directory")
	}
	defer root.Close()
	var report consoleReport
	defer func() {
		result = errors.Join(result, fsutil.WriteJSON(filepath.Join(state, "console-probes.json"), report))
	}()
	fmt.Fprintln(out, "Waiting for six directed guest SQL and Kubernetes probes on the QEMU consoles")
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		var ready bool
		report, ready, err = collectConsoleProbes(root, group, runID)
		if err != nil {
			return err
		}
		if ready {
			return json.NewEncoder(out).Encode(report)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("guest peer probes incomplete (%d of six reports); see console-probes.json: %w", len(report.Peers), ctx.Err())
		case <-ticker.C:
		}
	}
}
