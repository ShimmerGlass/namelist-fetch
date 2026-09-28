package hass

import (
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	mqttsrv "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

type broker struct {
	*mqttsrv.Server
	addr string

	mu       sync.Mutex
	messages map[string]string // last payload by topic
}

func startBroker(t *testing.T) *broker {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	srv := mqttsrv.New(&mqttsrv.Options{InlineClient: true})
	if err := srv.AddHook(new(auth.AllowHook), nil); err != nil {
		t.Fatal(err)
	}
	if err := srv.AddListener(listeners.NewTCP(listeners.Config{ID: "tcp", Address: addr})); err != nil {
		t.Fatal(err)
	}
	if err := srv.Serve(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	b := &broker{Server: srv, addr: addr, messages: map[string]string{}}
	err = srv.Subscribe("#", 1, func(_ *mqttsrv.Client, _ packets.Subscription, pk packets.Packet) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.messages[pk.TopicName] = string(pk.Payload)
	})
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func (b *broker) waitFor(t *testing.T, topic, want string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		got, ok := b.messages[topic]
		b.mu.Unlock()
		if ok && got == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	t.Fatalf("topic %q: got %q, want %q", topic, b.messages[topic], want)
}

func (b *broker) get(topic string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.messages[topic]
}

func TestSwitch(t *testing.T) {
	b := startBroker(t)

	const (
		commandTopic = "nlf/test/dev_test/blocking/command"
		stateTopic   = "nlf/test/dev_test/blocking/state"
		configTopic  = "homeassistant/device/test/dev_test/config"
	)

	// command retained by Home Assistant before we started, must be replayed
	if err := b.Publish(commandTopic, []byte("OFF"), true, 0); err != nil {
		t.Fatal(err)
	}

	h := New(Config{MQTTURL: "tcp://" + b.addr, ClientID: "test", TopicPrefix: "nlf/test", Origin: Origin{Name: "test"}})
	dev := h.NewDevice(DeviceDesc{Ids: "dev_test", Name: "Test"})
	sw := dev.NewSwitch("Blocking", "blocking", "")

	commands := make(chan bool, 10)
	sw.OnCommand(func(on bool) {
		commands <- on
		sw.SetState(on)
	})
	sw.SetState(true)

	h.Start()

	expectCommand := func(want bool) {
		t.Helper()
		select {
		case got := <-commands:
			if got != want {
				t.Fatalf("command = %v, want %v", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no command received")
		}
	}

	expectCommand(false)
	b.waitFor(t, stateTopic, "OFF")
	b.waitFor(t, "nlf/test/availability", "online")

	var disc struct {
		Dev  DeviceDesc
		Cmps map[string]SwitchDesc
	}
	if err := json.Unmarshal([]byte(b.get(configTopic)), &disc); err != nil {
		t.Fatalf("discovery payload: %v", err)
	}
	cmp := disc.Cmps["blocking"]
	if disc.Dev.Ids != "dev_test" || cmp.Platform != "switch" || cmp.CommandTopic != commandTopic || cmp.StateTopic != stateTopic || !cmp.Retain {
		t.Errorf("unexpected discovery payload: %+v", disc)
	}

	// invalid payloads are ignored
	if err := b.Publish(commandTopic, []byte("toggle"), false, 0); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(commandTopic, []byte("ON"), true, 0); err != nil {
		t.Fatal(err)
	}
	expectCommand(true)
	b.waitFor(t, stateTopic, "ON")

	select {
	case got := <-commands:
		t.Fatalf("unexpected command %v", got)
	default:
	}
}
