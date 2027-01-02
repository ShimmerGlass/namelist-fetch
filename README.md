# namelist-fetch

Fetch, refresh and combine namelist (pihole lists, adblocking etc) into a single file.

Use pihole lists with other dns proxies such as [dnscrypt-proxy](https://github.com/DNSCrypt/dnscrypt-proxy).

Lists can be in hosts format (`0.0.0.0 example.com`), contain one domain per line, or be DNS lists in adblock format (`||example.com^`).

Of the adblock format only `||example.com^` is read. Exceptions (`@@`) and rules with options or wildcards are skipped. With `NLF_FORMAT: address_and_name`
its subdomains are not blocked, a hosts file has no way to say it.

## Config

| Key                       | Default     | Description                                                                                                       |
| ------------------------- | ----------- | ----------------------------------------------------------------------------------------------------------------- |
| `NLF_TARGET_FILE`         | unset       | **Required**, Where to write the file. example: `blocked-names.txt`                                               |
| `NLF_TEMP_DIR`            | `/tmp`      | Where to write temporary files, created if missing                                                                |
| `NLF_LISTEN_ADDR`         | unset       | HTTP server listen address. Set to enable prometheus metrics. example: `:8080`                                    |
| `NLF_INTERVAL`            | `4h`        | How often to refresh lists                                                                                        |
| `NLF_LIST_[NAME]`         |             | Name and URL of list to fetch, can be set multiple times for multiple lists                                       |
| `NLF_FORMAT`              | `name_only` | Output format. either: `name_only`: only include the domain name (dnscrypt), or `address_and_name`: pihole format |
| `NLF_CONTROL_LISTEN_ADDR` | unset       | Control API listen address. Set to enable it. example: `:8081`                                                    |
| `NLF_STATE_FILE`          | unset       | File keeping the control API state, **required** with `NLF_CONTROL_LISTEN_ADDR`, directory created if missing     |
| `NLF_MQTT_URL`            | unset       | MQTT broker URL. Set to enable Home Assistant integration. example: `tcp://homeassistant:1883`                    |
| `NLF_MQTT_USERNAME`       | unset       | MQTT username                                                                                                     |
| `NLF_MQTT_PASSWORD`       | unset       | MQTT password                                                                                                     |
| `NLF_MQTT_DEVICE_ID`      | `default`   | Home Assistant device ID, set a different one per instance when running several                                   |

## Docker compose

```
services:
  namelist-fetch:
   image: shimmerglass/namelist-fetch:latest
   container_name: namelist-fetch
   restart: unless-stopped
   volumes:
     - ./dnscrypt:/config

   environment:
     NLF_LISTEN_ADDR: :8080
     NLF_INTERVAL: 4h
     NLF_FORMAT: name_only

     NLF_TARGET_FILE: /config/blocked-names.txt
     NLF_TEMP_DIR: /config/blocklists-parts

     NLF_LIST_ADS: https://media.githubusercontent.com/media/zachlagden/Pi-hole-Optimized-Blocklists/refs/heads/main/lists/advertising.txt
     NLF_LIST_TRACK: https://media.githubusercontent.com/media/zachlagden/Pi-hole-Optimized-Blocklists/refs/heads/main/lists/tracking.txt
     NLF_LIST_MALICIOUS: https://media.githubusercontent.com/media/zachlagden/Pi-hole-Optimized-Blocklists/refs/heads/main/lists/malicious.txt
     NLF_LIST_SUSPICIOUS: https://media.githubusercontent.com/media/zachlagden/Pi-hole-Optimized-Blocklists/refs/heads/main/lists/suspicious.txt
```

## Control API

Only enabled when `NLF_CONTROL_LISTEN_ADDR` is set, on its own port, separate from the metrics. It cannot be used together with the Home Assistant
integration: setting both `NLF_CONTROL_LISTEN_ADDR` and `NLF_MQTT_URL` is an error.

**The port has no authentication: anyone who can reach it can pause blocking. It must be filtered by the network.**

### Switches

- `blocking`: the global one. Off: nothing is blocked, whatever the lists' own switches say.
- `list-<name>`: one per list, with its name in lower case (`NLF_LIST_ADS` is `list-ads`). The switch name must be 1 to 32 of `a-z 0-9 _ -` and unique.

A list is in the target file when `blocking` and its own switch are on. The global switch never changes the lists' own: a list paused before a global pause is
still paused after it, and the end of its pause keeps running meanwhile. A name on two lists stays blocked while one of them is in the file.

Lists keep being refreshed during a pause. The DNS proxy must reload the file for a change to take effect.

### `GET /v1/switches`

```
{"switches": {
  "blocking": {"on": true, "left": null, "order": "", "available": true, "why": ""},
  "list-ads": {"on": false, "left": 1795, "order": "a1", "available": true, "why": ""}
}}
```

- `on`: the switch as applied. A list's is its own, also while `blocking` is off
- `left`: seconds until it goes back on by itself, at least 1, `null` if it will not
- `order`: id of the last order applied to this switch, `""` if none
- `available`: whether it can be turned on, always `true`
- `why`: `""`, or a short sentence when what was asked is not really in force: the target file could not be rewritten, all blocking is paused (on a list), the
  list was never downloaded (on a list), or no list was ever downloaded (on `blocking`, when none of the lists that should be in the file was)

### `POST /v1/switches/<name>`

```
{"order": "a1", "on": false, "for": 1800}
```

- `order`: id of the order, 1 to 64 of `A-Z a-z 0-9 _ -`. Sending the id of the last order applied to the switch again changes nothing
- `on`: **required**
- `for`: optional, only with `"on": false`, 1 to 604800 seconds. Without it the pause has no end

Answers `200` with the switch object once the state file is written, and the target file if its lists changed. Errors are `{"error": "..."}`: `400` invalid
request, `404` no such switch, `500` could not be applied, the previous state stays.

The state is saved to `NLF_STATE_FILE`, so pauses survive a restart, and those whose end passed in the meantime are over. Lists no longer configured are
forgotten, new ones are on. A pause never has more time left after a restart than its length, even if the clock is wrong. If the file is missing or cannot be read, everything is blocked. The API starts once the lists were loaded for the first time.

## Home Assistant

When `NLF_MQTT_URL` is set, a device is added to Home Assistant through [MQTT discovery](https://www.home-assistant.io/integrations/mqtt/#mqtt-discovery) with a **Blocking** switch.
Turning it off empties the target file, turning it back on writes the merged lists again. Lists keep being refreshed while blocking is off.

The last command is retained on the broker, so the switch state survives restarts.
Note that the DNS proxy must reload the file for the change to take effect.

## Metrics

only available if enabled with `NLF_LISTEN_ADDR`.

- `namelistfetch_list_status`: list last refresh status
- `namelistfetch_list_reload_time_seconds`: time taken to refresh the list
- `namelistfetch_list_last_fetch_unix`: last unix timestamp (seconds) when the list was last refreshed
- `namelistfetch_list_changed_unix`: last unix timestamp (seconds) when the content of the list changed, to notice a list that is no longer updated
- `namelistfetch_list_size`: number of entries in the list
- `namelistfetch_total_size`: number of entries in the output file, after deduplication
- `namelistfetch_blocking_enabled`: 1 if blocking is enabled, 0 if it was turned off
- `namelistfetch_list_enabled`: 1 if the list is in the target file, 0 if it is left out or was never downloaded
