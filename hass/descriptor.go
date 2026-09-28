package hass

type DeviceDesc struct {
	Ids             string `json:"ids"`
	Name            string `json:"name"`
	Manufacturer    string `json:"mf,omitempty"`
	Model           string `json:"mdl,omitempty"`
	SoftwareVersion string `json:"sw,omitempty"`
	SerialNumber    string `json:"sn,omitempty"`
	Hw              string `json:"hw,omitempty"`
}

type Origin struct {
	Name            string `json:"name"`
	SoftwareVersion string `json:"sw,omitempty"`
	URL             string `json:"url,omitempty"`
}

type DiscoveryDesc struct {
	Dev        DeviceDesc     `json:"dev"`
	Origin     Origin         `json:"o"`
	Components map[string]any `json:"cmps"`
	Qos        int            `json:"qos"`
}

type AvailabilityDesc struct {
	Topic string `json:"topic"`
}
