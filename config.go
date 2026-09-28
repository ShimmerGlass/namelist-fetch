package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// config env vars
const (
	envListenAddr = "NLF_LISTEN_ADDR"
	envTargetFile = "NLF_TARGET_FILE"
	envTempDir    = "NLF_TEMP_DIR"
	envListPrefix = "NLF_LIST_" // prefix, eg: NLF_LIST_
	envInterval   = "NLF_INTERVAL"
	envFormat     = "NLF_FORMAT"

	envMQTTURL      = "NLF_MQTT_URL"
	envMQTTUsername = "NLF_MQTT_USERNAME"
	envMQTTPassword = "NLF_MQTT_PASSWORD"
	envMQTTDeviceID = "NLF_MQTT_DEVICE_ID"
)

// config vars
var (
	cfgListenAddr string
	cfgTargetFile string
	cfgTempDir    string
	cfgBlocklists []listConfig
	cfgInterval   time.Duration
	cfgFormat     string

	cfgMQTTURL      string
	cfgMQTTUsername string
	cfgMQTTPassword string
	cfgMQTTDeviceID string
)

const (
	formatNameOnly       = "name_only"
	formatAddressAndName = "address_and_name"
)

type listConfig struct {
	Name string
	URL  string
}

func loadConfig() error {
	var err error

	cfgListenAddr = os.Getenv(envListenAddr)

	if v := os.Getenv(envInterval); v != "" {
		cfgInterval, err = time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("cannot parse %s: %w", envInterval, err)
		}
	} else {
		cfgInterval = 4 * time.Hour
	}

	if v := os.Getenv(envFormat); v != "" {
		if v != formatNameOnly && v != formatAddressAndName {
			return fmt.Errorf("invalid %s: expected %s or %s", envFormat, formatNameOnly, formatAddressAndName)
		}

		cfgFormat = v
	} else {
		cfgFormat = formatNameOnly
	}

	cfgBlocklists, err = getLists()
	if err != nil {
		return err
	}

	if v := os.Getenv(envTempDir); v != "" {
		cfgTempDir = os.Getenv(envTempDir)
	} else {
		cfgTempDir = "/tmp"
	}

	err = os.MkdirAll(cfgTempDir, 0o755)
	if err != nil {
		return fmt.Errorf("cannot create %s: %w", envTempDir, err)
	}

	if v := os.Getenv(envTargetFile); v != "" {
		cfgTargetFile = os.Getenv(envTargetFile)
	} else {
		return fmt.Errorf("%s not set", envTargetFile)
	}

	err = loadMQTTConfig()
	if err != nil {
		return err
	}

	http.DefaultClient.Timeout = 30 * time.Second

	return nil
}

func getLists() ([]listConfig, error) {
	lists := []listConfig{}

	for _, ev := range os.Environ() {
		k, listURL, _ := strings.Cut(ev, "=")
		name, ok := strings.CutPrefix(k, envListPrefix)
		if !ok {
			continue
		}

		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			return nil, fmt.Errorf("%s: invalid list name %q", k, name)
		}

		u, err := url.Parse(listURL)
		if err != nil {
			return nil, fmt.Errorf("blocklist %q: invalid url: %w", name, err)
		}
		if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("blocklist %q: invalid url %q: expected an http or https url", name, listURL)
		}

		lists = append(lists, listConfig{
			Name: name,
			URL:  listURL,
		})
	}

	if len(lists) == 0 {
		return nil, fmt.Errorf("no blocklist configured, set %sXXX", envListPrefix)
	}

	return lists, nil
}

func loadMQTTConfig() error {
	cfgMQTTURL = os.Getenv(envMQTTURL)
	if cfgMQTTURL == "" {
		return nil
	}

	u, err := url.Parse(cfgMQTTURL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid %s %q: expected eg. tcp://host:1883", envMQTTURL, cfgMQTTURL)
	}

	cfgMQTTUsername = os.Getenv(envMQTTUsername)
	cfgMQTTPassword = os.Getenv(envMQTTPassword)

	cfgMQTTDeviceID = os.Getenv(envMQTTDeviceID)
	if cfgMQTTDeviceID == "" {
		cfgMQTTDeviceID = "default"
	}
	if strings.ContainsAny(cfgMQTTDeviceID, "/#+ ") {
		return fmt.Errorf("invalid %s %q: must not contain '/', '#', '+' or spaces", envMQTTDeviceID, cfgMQTTDeviceID)
	}

	return nil
}
