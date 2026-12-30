package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	whyNotWritten = "the target file could not be rewritten"
	whyAllPaused  = "all blocking is paused"
	whyNoList     = "the list was never downloaded"
	whyNoLists    = "no list was ever downloaded"

	maxOrderBody = 4 * 1024
	maxPause     = 7 * 24 * time.Hour
	maxKeyShown  = 40 // characters of an unknown key named in an error
)

var (
	orderIDRegexp    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	switchNameRegexp = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
)

type order struct {
	Order string `json:"order"`
	On    *bool  `json:"on"`
	For   *int64 `json:"for"` // seconds
}

type switchStatus struct {
	On        bool   `json:"on"`
	Left      *int64 `json:"left"`
	Order     string `json:"order"`
	Available bool   `json:"available"`
	Why       string `json:"why"`
}

func startControl() {
	if cfgControlListenAddr == "" {
		return
	}

	go func() {
		for range time.Tick(time.Second) {
			mergeMu.Lock()
			tickLocked()
			mergeMu.Unlock()
		}
	}()

	srv := &http.Server{
		Addr:              cfgControlListenAddr,
		Handler:           controlHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
	}

	go func() {
		err := srv.ListenAndServe()
		if err != nil {
			slog.Error(err.Error())
			os.Exit(1)
		}
	}()
}

func controlHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/switches", getSwitches)
	mux.HandleFunc("POST /v1/switches/{name}", postSwitch)
	return mux
}

func getSwitches(w http.ResponseWriter, _ *http.Request) {
	mergeMu.Lock()
	tickLocked()
	switches := map[string]switchStatus{}
	for _, name := range switchNames() {
		switches[name] = statusLocked(name)
	}
	mergeMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"switches": switches})
}

func postSwitch(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !slices.Contains(switchNames(), name) {
		writeError(w, http.StatusNotFound, "no such switch")
		return
	}

	o, err := readOrder(http.MaxBytesReader(w, r.Body, maxOrderBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	status, err := applyOrder(name, o)
	if err != nil {
		slog.Error("failed to apply order", "switch", name, "order", o.Order, "err", err.Error())
		writeError(w, http.StatusInternalServerError, "the order could not be applied, see the daemon log")
		return
	}

	writeJSON(w, http.StatusOK, status)
}

func readOrder(body io.Reader) (order, error) {
	var o order

	b, err := io.ReadAll(body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return o, errors.New("body over 4 KiB")
		}
		return o, errors.New("could not read the body")
	}

	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	err = dec.Decode(&o)
	if err != nil {
		return o, decodeError(err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return o, errors.New("invalid body: data after the order")
	}

	switch {
	case !orderIDRegexp.MatchString(o.Order):
		return o, errors.New("order must be 1 to 64 of A-Z a-z 0-9 _ -")
	case o.On == nil:
		return o, errors.New("on is required")
	case o.For != nil && *o.On:
		return o, errors.New("for only goes with on=false")
	case o.For != nil && (*o.For < 1 || *o.For > int64(maxPause/time.Second)):
		return o, errors.New("for must be 1 to 604800 seconds")
	}

	return o, nil
}

// decodeError turns a JSON decoding error into a short one for a person.
func decodeError(err error) error {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("invalid body: not JSON")
	}

	var wrongType *json.UnmarshalTypeError
	if errors.As(err, &wrongType) {
		if wrongType.Field == "" {
			return errors.New("invalid body: not an object")
		}
		return fmt.Errorf("invalid body: wrong type for %s", wrongType.Field)
	}

	// encoding/json has no type for this one
	if quoted, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		if key, err := strconv.Unquote(quoted); err == nil {
			runes := []rune(key)
			return fmt.Errorf("invalid body: unknown field %q", string(runes[:min(len(runes), maxKeyShown)]))
		}
	}

	return errors.New("invalid body")
}

// applyOrder applies an order unless it is the last one applied to the switch,
// and returns the resulting state of the switch.
func applyOrder(name string, o order) (switchStatus, error) {
	mergeMu.Lock()
	defer mergeMu.Unlock()

	tickLocked()

	if o.Order != blockState[name].Order {
		next := switchState{Paused: !*o.On, Order: o.Order}
		if o.For != nil {
			next.Until = now().Add(time.Duration(*o.For) * time.Second)
			next.For = *o.For
		}

		err := changeSwitchLocked(name, next)
		if err != nil {
			return switchStatus{}, err
		}
	}

	return statusLocked(name), nil
}

// appliedOnLocked returns whether the switch is on in what is in force. mergeMu
// must be held.
func appliedOnLocked(name string) bool {
	return !filePausedLocked()[name]
}

// statusLocked returns the state of a switch. mergeMu must be held.
func statusLocked(name string) switchStatus {
	state := blockState[name]

	s := switchStatus{
		On:        appliedOnLocked(name),
		Order:     state.Order,
		Available: true,
	}

	switch {
	case appliedPaused == nil || appliedPaused[name] != state.Paused:
		s.Why = whyNotWritten
	case name != switchBlocking && !appliedOnLocked(switchBlocking):
		s.Why = whyAllPaused
	case name == switchBlocking && nothingDownloadedLocked():
		s.Why = whyNoLists
	case slices.ContainsFunc(cfgBlocklists, func(list listConfig) bool {
		return listSwitch(list.Name) == name && missingLists[list.Name]
	}):
		s.Why = whyNoList
	}

	if state.Paused && !state.Until.IsZero() {
		// rounded up: 0 would read as over
		// a slow write of the target file can leave the end behind us
		left := max(int64((state.Until.Sub(now())+time.Second-1)/time.Second), 1)
		s.Left = &left
	}

	return s
}

func writeError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("failed to write response", "err", err.Error())
	}
}
