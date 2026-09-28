package hass

import (
	"encoding/json"
	"fmt"
	"path"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

type entity interface {
	start() error
}

type Device struct {
	mqtt mqtt.Client

	topicPrefix       string
	availabilityTopic string
	nodeID            string

	desc     DiscoveryDesc
	entities []entity
}

func (h *Hass) NewDevice(desc DeviceDesc) *Device {
	d := &Device{
		mqtt:              h.mqtt,
		topicPrefix:       path.Join(h.topicPrefix, desc.Ids),
		availabilityTopic: h.availabilityTopic,
		nodeID:            path.Base(h.topicPrefix),
		desc: DiscoveryDesc{
			Dev:        desc,
			Origin:     h.origin,
			Components: map[string]any{},
		},
	}
	h.devs = append(h.devs, d)

	return d
}

func (d *Device) start() error {
	for _, c := range d.entities {
		err := c.start()
		if err != nil {
			return err
		}
	}

	return nil
}

func (d *Device) publish() error {
	payload, err := json.Marshal(d.desc)
	if err != nil {
		return fmt.Errorf("hass: device publish: %w", err)
	}

	topic := path.Join("homeassistant", "device", d.nodeID, d.desc.Dev.Ids, "config")
	return wait(d.mqtt.Publish(topic, 0, true, payload), "device publish")
}

func wait(tok mqtt.Token, op string) error {
	tok.Wait()
	err := tok.Error()
	if err != nil {
		return fmt.Errorf("hass: %s: %w", op, err)
	}

	return nil
}
