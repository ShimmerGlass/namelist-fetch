// Package hass exposes entities to Home Assistant using MQTT discovery.
package hass

import (
	"log/slog"
	"path"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

type Hass struct {
	origin Origin

	topicPrefix       string
	availabilityTopic string
	mqtt              mqtt.Client

	devs []*Device
}

type Config struct {
	MQTTURL     string
	Username    string
	Password    string
	ClientID    string
	TopicPrefix string
	Origin      Origin
}

func New(cfg Config) *Hass {
	availabilityTopic := path.Join(cfg.TopicPrefix, "availability")
	h := &Hass{
		origin:            cfg.Origin,
		topicPrefix:       cfg.TopicPrefix,
		availabilityTopic: availabilityTopic,
	}

	opts := mqtt.NewClientOptions().
		AddBroker(cfg.MQTTURL).
		SetClientID(cfg.ClientID).
		SetUsername(cfg.Username).
		SetPassword(cfg.Password).
		SetConnectTimeout(10*time.Second).
		SetWriteTimeout(10*time.Second).
		SetKeepAlive(30*time.Second).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetWill(availabilityTopic, "offline", 0, true).
		SetOnConnectHandler(func(mqtt.Client) {
			slog.Info("hass mqtt connected")
			// also runs on reconnects: subscriptions are not kept by the broker
			// and Home Assistant may have missed the discovery / online messages
			err := h.setup()
			if err != nil {
				slog.Error("hass setup", "err", err)
			}
		}).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			slog.Warn("hass mqtt connection lost", "err", err)
		})

	h.mqtt = mqtt.NewClient(opts)

	return h
}

// Start connects to the broker in the background, retrying until it succeeds.
func (h *Hass) Start() {
	h.mqtt.Connect()
}

func (h *Hass) setup() error {
	for _, dev := range h.devs {
		err := dev.publish()
		if err != nil {
			return err
		}

		err = dev.start()
		if err != nil {
			return err
		}
	}

	return wait(h.mqtt.Publish(h.availabilityTopic, 0, true, "online"), "availability publish")
}
