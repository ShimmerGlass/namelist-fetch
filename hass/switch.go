package hass

import (
	"log/slog"
	"path"
	"strings"
	"sync"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

type SwitchDesc struct {
	Availability     []AvailabilityDesc `json:"availability"`
	AvailabilityMode string             `json:"availability_mode"`
	Platform         string             `json:"p"`
	DeviceClass      string             `json:"device_class,omitempty"`
	Icon             string             `json:"icon,omitempty"`
	StateTopic       string             `json:"state_topic"`
	CommandTopic     string             `json:"command_topic"`
	UniqueID         string             `json:"unique_id"`
	Name             string             `json:"name"`
	Retain           bool               `json:"retain"`
	Optimistic       bool               `json:"optimistic"`
}

type Switch struct {
	mqtt mqtt.Client
	desc SwitchDesc

	mu       sync.Mutex
	state    bool
	hasState bool

	callbacks []func(bool)
}

func (d *Device) NewSwitch(name, id, icon string) *Switch {
	desc := SwitchDesc{
		Platform:     "switch",
		Icon:         icon,
		StateTopic:   path.Join(d.topicPrefix, id, "state"),
		CommandTopic: path.Join(d.topicPrefix, id, "command"),
		Availability: []AvailabilityDesc{
			{Topic: d.availabilityTopic},
		},
		AvailabilityMode: "all",
		UniqueID:         d.desc.Dev.Ids + "_" + id,
		Name:             name,
		// commands are retained so that the last one is replayed on subscribe, restoring the state after a restart
		Retain:     true,
		Optimistic: false,
	}

	d.desc.Components[id] = desc

	s := &Switch{
		mqtt: d.mqtt,
		desc: desc,
	}

	d.entities = append(d.entities, s)

	return s
}

func (s *Switch) start() error {
	// publish the current state before subscribing: a retained command received on subscribe may then update it
	s.mu.Lock()
	if s.hasState {
		s.publishState()
	}
	s.mu.Unlock()

	return wait(s.mqtt.Subscribe(s.desc.CommandTopic, 0, func(c mqtt.Client, m mqtt.Message) {
		payload := string(m.Payload())

		var isOn bool
		switch {
		case strings.EqualFold(payload, "on"):
			isOn = true
		case strings.EqualFold(payload, "off"):
			isOn = false
		default:
			slog.Warn("hass: invalid switch command", "topic", m.Topic(), "payload", payload)
			return
		}

		for _, cb := range s.callbacks {
			cb(isOn)
		}
	}), "switch subscribe")
}

// OnCommand registers a callback called when Home Assistant turns the switch on or off.
// Must be called before Start.
func (s *Switch) OnCommand(cb func(bool)) {
	s.callbacks = append(s.callbacks, cb)
}

// SetState reports the switch state to Home Assistant. The state is kept and
// published again on reconnect.
func (s *Switch) SetState(status bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state = status
	s.hasState = true

	if s.mqtt.IsConnectionOpen() {
		s.publishState()
	}
}

// publishState must not wait on the token: it can be called from a message handler.
func (s *Switch) publishState() {
	payload := "OFF"
	if s.state {
		payload = "ON"
	}
	s.mqtt.Publish(s.desc.StateTopic, 0, true, payload)
}
