# namelist-fetch

Fetch, refresh and combine namelist (pihole lists, adblocking etc) into a single file.

Use pihole lists with other dns proxies such as [dnscrypt-proxy](https://github.com/DNSCrypt/dnscrypt-proxy).

Lists can be in hosts format (`0.0.0.0 example.com`) or contain one domain per line.

## Config

| Key                  | Default     | Description                                                                                                       |
| -------------------- | ----------- | ----------------------------------------------------------------------------------------------------------------- |
| `NLF_TARGET_FILE`    | unset       | **Required**, Where to write the file. example: `blocked-names.txt`                                               |
| `NLF_TEMP_DIR`       | `/tmp`      | Where to write temporary files, created if missing                                                                |
| `NLF_LISTEN_ADDR`    | unset       | HTTP server listen address. Set to enable prometheus metrics. example: `:8080`                                    |
| `NLF_INTERVAL`       | `4h`        | How often to refresh lists                                                                                        |
| `NLF_LIST_[NAME]`    |             | Name and URL of list to fetch, can be set multiple times for multiple lists                                       |
| `NLF_FORMAT`         | `name_only` | Output format. either: `name_only`: only include the domain name (dnscrypt), or `address_and_name`: pihole format |
| `NLF_MQTT_URL`       | unset       | MQTT broker URL. Set to enable Home Assistant integration. example: `tcp://homeassistant:1883`                    |
| `NLF_MQTT_USERNAME`  | unset       | MQTT username                                                                                                     |
| `NLF_MQTT_PASSWORD`  | unset       | MQTT password                                                                                                     |
| `NLF_MQTT_DEVICE_ID` | `default`   | Home Assistant device ID, set a different one per instance when running several                                   |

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
- `namelistfetch_list_size`: number of entries in the list
- `namelistfetch_total_size`: number of entries in the output file, after deduplication
- `namelistfetch_blocking_enabled`: 1 if blocking is enabled, 0 if it was turned off from Home Assistant
