package main

import (
	"log/slog"

	"github.com/ShimmerGlass/namelist-fetch/hass"
)

func startHass() {
	if cfgMQTTURL == "" {
		return
	}

	h := hass.New(hass.Config{
		MQTTURL:     cfgMQTTURL,
		Username:    cfgMQTTUsername,
		Password:    cfgMQTTPassword,
		ClientID:    "namelistfetch_" + cfgMQTTDeviceID,
		TopicPrefix: "namelistfetch/" + cfgMQTTDeviceID,
		Origin: hass.Origin{
			Name: "namelist-fetch",
			URL:  "https://github.com/ShimmerGlass/namelist-fetch",
		},
	})

	dev := h.NewDevice(hass.DeviceDesc{
		Ids:  "namelistfetch_" + cfgMQTTDeviceID,
		Name: "Namelist fetch " + cfgMQTTDeviceID,
	})

	blocking := dev.NewSwitch("Blocking", "blocking", "mdi:shield-check")
	blocking.OnCommand(func(enabled bool) {
		err := setBlocking(enabled)
		if err != nil {
			slog.Error("failed to set blocking", "enabled", enabled, "err", err.Error())
		}
		blocking.SetState(blockingEnabled())
	})
	blocking.SetState(blockingEnabled())

	h.Start()
}
