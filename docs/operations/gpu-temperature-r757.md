# GPU temperature and throttling: two different thresholds (R757)

**Audience.** A stand operator who sees lines like
`backend GPU горячее заданного предела (soft, не блокирует) temperature=88 threshold=85`
in the balancer log and wants to understand what it means and which temperature
is "really critical".

## In short

There are TWO thresholds, and they are unrelated:

| | Balancer threshold (soft) | Hardware throttling of the card |
|---|---|---|
| Set by | operator: `LB_GPU_MAX_TEMP` / "GPU Max Temperature" in Settings | the card itself (VBIOS/driver) |
| Default value | **85 °C** | usually **90-95 °C** (depends on the card) |
| What happens when exceeded | the balancer writes a WARN and marks the node as overheated in Monitor; **requests are not blocked** | the card lowers clocks (and performance), then may shut down |
| Can it be changed from the WebUI | yes: Settings -> "Resource limits" -> `GPU Max Temperature (°C)` | no |

So 88 °C with a threshold of 85 is **not a failure**: the balancer warns that the
card is close to the zone where the hardware starts dropping clocks. The hardware
intervenes itself, by its own threshold.

## Where it is visible

- **Monitor -> backends table**: next to GPU% there is a `NN °C` badge.
  - normal colour - temperature far from the threshold;
  - yellow - within 10 °C of the threshold;
  - red - above the threshold **or** the card already reports thermal throttling.
  Hover shows the balancer threshold, NVML throttle reasons and whether they were
  measured at all.
- **Warnings dock** (Monitor):
  - `Бэкенд ...: температура GPU ... выше порога ...` - a soft warning;
  - `Бэкенд ...: карта сообщает троттлинг (...) при ... °C` - throttling is already
  a fact.
- **Settings -> Resource limits -> GPU Max Temperature (°C)**: the value, bounds
  [50, 120] and a hint with the nodes' current temperatures. An empty field means
  "restore the default 85".
- **API**: `GET /api/v1/cluster/config` (`gpuMaxTemp`, `gpuMaxTempDefault`,
  `gpuMaxTempMin`, `gpuMaxTempMax`), `PUT /api/v1/cluster/config`
  (`{"gpuMaxTemp": 92}`), `GET /api/v1/cluster` (`gpuMaxTemp` in the state).

## What "no data" means

Throttle reasons come from NVML (`clocks_throttle_reasons.active`) and are
translated into a list of words (`hw_thermal_slowdown`, `sw_power_cap`, ...).
`throttleKnown=false` means "not measured" (old agent, card without NVML), NOT
"no throttling" - the panel phrases these differently.

## Which value to set

- **85 °C (default)** - a safe point for consumer cards in a rack: the warning
  arrives before the hardware starts cutting clocks.
- **90-92 °C** - if the card is datacenter (A10/A100/H100) and you know its
  hardware threshold is higher; warnings become rarer but stay useful.
- **Above 95 °C** is pointless: by then the card already throttles and the balancer
  simply stops warning about real degradation.
- **Below 75 °C** - the warning becomes constant background under load and stops
  being a signal.

The threshold only affects display and warnings. It does not influence node
selection or admission: overheating does not block requests (unlike VRAM/RAM/disk).

## If the card runs hot

Order of actions (from cheap to expensive):

1. Look at the temperature badge and throttle reasons in Monitor: `sw_power_cap`
   is a power limit, not overheating; `hw_thermal_slowdown` is real overheating.
2. Check airflow/room temperature and dust in the heatsinks - the most common
   source of 88-95 °C on a home stand.
3. Reduce the heat by computation: less `n_ctx`, `kvCacheType=q8_0/q4_0`, fewer
   layers on the GPU (`numGpuLayers`) - at the same model quality this lowers both
   power draw and temperature.
4. Limit the card power (`nvidia-smi -pl <W>`) - it lowers temperature more than
   performance.

## Related documents

- [troubleshooting.ru.md](troubleshooting.ru.md) - the "worker hangs..." section.
- [model-tuning-reference.ru.md](model-tuning-reference.ru.md) - window, KV-cache,
  layers.
- [balancing-guide.md](../architecture/balancing-guide.md) - what the balancer
  really looks at when choosing a node.