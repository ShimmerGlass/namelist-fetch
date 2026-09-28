package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// address used in address_and_name format for lists that only contain names
const defaultAddress = "0.0.0.0"

// max line length accepted when reading lists
const maxLineSize = 1024 * 1024

// names found in hosts files that must never be blocked
var hostsNames = map[string]struct{}{
	"localhost":             {},
	"localhost.localdomain": {},
	"local":                 {},
	"broadcasthost":         {},
	"ip6-localhost":         {},
	"ip6-loopback":          {},
	"ip6-localnet":          {},
	"ip6-mcastprefix":       {},
	"ip6-allnodes":          {},
	"ip6-allrouters":        {},
	"ip6-allhosts":          {},
}

var (
	// serializes writes to the target file, which happen from the reload loop and from hass commands
	mergeMu sync.Mutex

	// when set, the target file is written empty
	blockingDisabled atomic.Bool
)

func blockingEnabled() bool {
	return !blockingDisabled.Load()
}

// setBlocking enables or disables blocking and rewrites the target file accordingly.
func setBlocking(enabled bool) error {
	blockingDisabled.Store(!enabled)
	slog.Info("blocking changed", "enabled", enabled)
	return mergeLists()
}

func reloadLists() {
	for _, list := range cfgBlocklists {
		start := time.Now()
		err := loadList(list)
		elapsed := time.Since(start)
		metricListReloadTime.WithLabelValues(list.Name).Set(elapsed.Seconds())

		if err != nil {
			slog.With("name", list.Name, "url", list.URL).Error("reload failed", "err", err.Error())
			metricListStatus.WithLabelValues(list.Name).Set(0)
		} else {
			metricListStatus.WithLabelValues(list.Name).Set(1)
			metricListLastFetch.WithLabelValues(list.Name).SetToCurrentTime()
		}
	}

	err := mergeLists()
	if err != nil {
		slog.Error("failed to merge lists", "err", err.Error())
	}
}

func loadList(list listConfig) (err error) {
	log := slog.With("name", list.Name, "url", list.URL)

	targetPath := filepath.Join(cfgTempDir, list.Name)
	targetPathTmp := targetPath + ".tmp"
	etagPath := targetPath + ".etag"

	targetTmp, err := os.OpenFile(targetPathTmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}

	defer func() {
		_ = targetTmp.Close()
		_ = os.Remove(targetPathTmp)
	}()

	etag, err := readETag(etagPath, targetPath)
	if err != nil {
		return err
	}

	log.Debug("loading list")
	req, err := http.NewRequest(http.MethodGet, list.URL, nil)
	if err != nil {
		return err
	}
	if etag != "" {
		req.Header.Add("If-None-Match", etag)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode == http.StatusNotModified {
		log.Info("list did not change")
		return nil
	}

	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("invalid status code %d", res.StatusCode)
	}

	log.Debug("writing list", "target", targetPathTmp)
	err = transform(res.Body, targetTmp)
	if err != nil {
		return err
	}

	err = targetTmp.Close()
	if err != nil {
		return err
	}

	// drop the previous etag first so that it can never be associated with the new content
	err = os.Remove(etagPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	log.Debug("renaming", "from", targetPathTmp, "to", targetPath)
	err = os.Rename(targetPathTmp, targetPath)
	if err != nil {
		return err
	}

	if etag := res.Header.Get("ETag"); etag != "" {
		err = os.WriteFile(etagPath, []byte(cfgFormat+"\n"+etag), 0o644)
		if err != nil {
			return err
		}
	}

	log.Info("list updated")

	return nil
}

// readETag returns the etag to send for a list, or "" if the cached list
// is missing or was written with a different format.
func readETag(etagPath, targetPath string) (string, error) {
	_, err := os.Stat(targetPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}

	b, err := os.ReadFile(etagPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}

	format, etag, ok := strings.Cut(string(b), "\n")
	if !ok || format != cfgFormat {
		return "", nil
	}

	return etag, nil
}

func newScanner(in io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(in)
	s.Buffer(make([]byte, 64*1024), maxLineSize)
	return s
}

func writeLine(out *bufio.Writer, line string) error {
	_, err := out.WriteString(line)
	if err != nil {
		return err
	}

	return out.WriteByte('\n')
}

func transform(in io.Reader, out io.Writer) error {
	bout := bufio.NewWriter(out)
	bin := newScanner(in)

	for bin.Scan() {
		line, _, _ := strings.Cut(bin.Text(), "#")
		fields := strings.Fields(line)

		var addr string
		var names []string
		switch len(fields) {
		case 0:
			continue
		case 1: // domain only
			addr, names = defaultAddress, fields
		default: // hosts format
			addr, names = fields[0], fields[1:]
		}

		for _, name := range names {
			name = strings.ToLower(name)
			if _, ok := hostsNames[name]; ok {
				continue
			}
			if net.ParseIP(name) != nil {
				continue
			}

			var outLine string
			switch cfgFormat {
			case formatNameOnly:
				outLine = name
			case formatAddressAndName:
				outLine = addr + " " + name
			}

			err := writeLine(bout, outLine)
			if err != nil {
				return err
			}
		}
	}

	err := bin.Err()
	if err != nil {
		return fmt.Errorf("reading list: %w", err)
	}

	return bout.Flush()
}

func mergeLists() error {
	mergeMu.Lock()
	defer mergeMu.Unlock()

	enabled := blockingEnabled()

	targetPath := cfgTargetFile
	targetPathTmp := targetPath + ".tmp"

	targetTmp, err := os.OpenFile(targetPathTmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}

	defer func() {
		_ = targetTmp.Close()
		_ = os.Remove(targetPathTmp)
	}()

	bTargetTmp := bufio.NewWriter(targetTmp)
	seen := map[string]struct{}{}
	listSizes := map[string]int{}

	if enabled {
		for _, list := range cfgBlocklists {
			size, err := mergeList(list, bTargetTmp, seen)
			if err != nil {
				return fmt.Errorf("list %q: %w", list.Name, err)
			}
			listSizes[list.Name] = size
		}
	}

	err = bTargetTmp.Flush()
	if err != nil {
		return err
	}

	err = targetTmp.Close()
	if err != nil {
		return err
	}

	err = os.Rename(targetPathTmp, targetPath)
	if err != nil {
		return err
	}

	// list sizes are not computed when blocking is disabled, keep the previous values
	if enabled {
		metricListSize.Reset()
		for name, size := range listSizes {
			metricListSize.WithLabelValues(name).Set(float64(size))
		}
	}
	metricSize.Set(float64(len(seen)))
	metricBlockingEnabled.Set(boolToFloat(enabled))

	slog.Info("lists merged", "blocking", enabled, "size", len(seen))

	return nil
}

// mergeList appends the entries of list not already in seen to to, and returns
// the number of entries in list.
func mergeList(list listConfig, to *bufio.Writer, seen map[string]struct{}) (int, error) {
	inPath := filepath.Join(cfgTempDir, list.Name)
	in, err := os.Open(inPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}

	defer func() { _ = in.Close() }()

	bin := newScanner(in)
	size := 0

	for bin.Scan() {
		line := bin.Text()
		size++

		// dedup on the name so that the same name with different addresses is only included once
		key := line
		if i := strings.LastIndexByte(line, ' '); i >= 0 {
			key = line[i+1:]
		}

		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}

		err := writeLine(to, line)
		if err != nil {
			return 0, err
		}
	}

	err = bin.Err()
	if err != nil {
		return 0, err
	}

	return size, nil
}
