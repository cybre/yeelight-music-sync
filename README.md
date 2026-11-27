# Yeelight Music Sync

A small CLI that listens to an audio input, analyses it in real time, and drives a Yeelight bulb in music mode, so the light pulses, shimmers and changes colour with whatever is playing.

## How It Works

1. **Audio capture** - PortAudio streams audio from the chosen input (a microphone, or a loopback device for system audio; see Troubleshooting).
2. **Listening** - `internal/dsp` measures each block of audio and `internal/patterns` turns that into what the music is doing: kicks, snares and hi-hats, loudness and intensity, harmony and melody, tempo, and new sections, build-ups and drops. None of it assumes a genre.
3. **Mapping** - `internal/controller` turns that into one colour, with a separate effect for each part of the music:
   - **Loudness** sets the base brightness.
   - **Kicks** flash the brightness, deeper the harder the kick and the more intense the section. Held bass notes keep a little of it up.
   - **Kicks on the beat** also step the hue to a neighbouring shade and back.
   - **Snares and plucked notes** nudge the hue; **hi-hats and cymbals** wash it towards white.
   - **Sections** each get a home colour: cool for calm passages, warm for intense ones. It changes when the music changes character, at once on a **drop**, and by a small step at each phrase.
   - **Chords and melody** move the hue around the home colour.
   - A **build-up** bleaches the colour and raises the brightness until the drop releases it.

   Everything is measured against the music itself, so a quiet acoustic song and a loud dance track both use the light's full range.
4. **Bulb control** - The bulb is switched into music mode and colour updates are streamed to it, as many as the music needs and the light can take.

## Prerequisites

- Go ≥ 1.24
- A Yeelight bulb that supports music mode and is reachable on the local network
- PortAudio runtime (macOS/Linux packages or Windows DLLs)

## Running It

```bash
go run ./cmd/controller
```

Choose a bulb and an audio device in the interactive setup (`↑/↓` or `j/k` to move, `enter` to confirm), or pass `--bulb` and `--device`. Add `--visualize` for a terminal dashboard of the colour, tempo and analysis; quit it with `q`, `esc` or `ctrl+c`.

![Terminal visualiser preview](screenshots/visualizer.png)

To build a binary that takes the same flags:

```bash
go build -o yeelight-controller ./cmd/controller
```

### Flags

| Flag | Description |
| ---- | ----------- |
| `--bulb` | Bulb address (`ip[:port]`), or on Linux its hardware address (`aa:bb:cc:dd:ee:ff`) to find it wherever the router puts it; skips discovery |
| `--device` | Audio input index |
| `--softness` | How gently the brightness moves: at `0` flashes snap, at `1` they swell and fade. Default `0` |
| `--glide` | How gently the colour moves: at `0` colours cut, at `1` they drift. Default `0.1` |
| `--punch` | How deep the flashes go, from `0` (none) to `1.5`. Default `1` |
| `--colour` | How far chords, melody and snares move the hue within a section, from `0` to `2`. Default `1` |
| `--beat-colour` | How far each kick on the beat steps the hue, from `0` (off) to `2`. Default `1` |
| `--max-rate` | Cap on colour updates per second; flashes skip it. Default `0`: no cap |
| `--silence-db` | Input below this level, in dBFS, is silence however long it lasts. Set it above the input's noise with nothing playing. Default `-70` |
| `--tuning` | Load settings saved by the workbench (see [Recording and tuning](#recording-and-tuning)); flags override it |
| `--record` | Record the audio input to a file instead of driving the light |
| `--visualize` | Show the terminal visualiser |
| `--debug` | Verbose logs |
| `--sample-rate`, `--frame-size`, `--channels`, `--latency-ms` | Audio capture overrides |

Every other workbench setting (kick, section and drop detection) has a flag too; `--help` lists them all with their ranges and defaults.

With `--visualize` the UI takes over the terminal: logs go to stderr, and only warnings and errors are shown unless `--debug` is given.

## Behaviour Notes

- The controller turns the bulb on if it is off, and off again on exit.
- When nothing has played for 15 seconds (and from the start, until something plays), it turns the light off and closes the connection, so nothing is sent to the bulb at all: no colours, keep-alives or status checks. When music plays again it reconnects and turns the light on, which takes about half a second. What counts as nothing playing is set by `--silence-db`.
- Music mode is required: if the bulb doesn't support it, or never connects back to the controller, the program exits with an error.
- The light can take about 50 commands a second (measured on a Light Strip Pro). So a colour is sent only when it has visibly changed and the light has taken in the ones before it; a colour that has to wait is replaced by any newer one.
- The controller keeps the light's Wi-Fi awake with a small filler packet every 20 ms and a keep-alive during quiet passages. Without them commands arrive up to 180 ms late.
- If the bulb stops answering, updates slow to 5 a second until it answers again. If the connection is lost the controller reconnects, and the light comes back in step with the song.
- If the audio stream is lost the program shuts down cleanly.

## Recording and tuning

Tune how the light reacts against songs recorded once, offline, instead of replaying each song to the light.

1. **Record** a song (the light isn't used while recording):

   ```bash
   go run ./cmd/controller --record recordings/my-song
   ```

   Pick the input, play the song, and press `q` when it ends. This saves `my-song.wav` (16-bit mono, about 5.5 MB a minute) and `my-song.json` (details and marks). Recordings are copies of the music, so keep them to yourself; `recordings/` is git-ignored.

2. **Open the workbench**, a local web page:

   ```bash
   go run ./cmd/replay --serve --strip recordings
   ```

   Then open <http://127.0.0.1:8765>. Each recording gets a timeline of what the light did and what the music was doing.
   - **Mark** the moments the light should react to: `d` at a drop, `m` anywhere else. Click a mark to select it, drag to move it, Backspace to delete it.
   - **Move the sliders**: the song replays at once, and the table compares every recording with the saved settings (drops found and false, colour changes, sections, updates per second, tempo).
   - **See it on the light**: with `--strip` (and `--bulb <ip>` if you have several lights) the light follows the song as it plays. Adjust **Offset** if it seems early or late.
   - **Save** writes `tuning.json`. Run the light with it:

     ```bash
     go run ./cmd/controller --tuning tuning.json
     ```

   A `drop` mark counts as found when a drop is detected from 1 s before to 2 s after it; any other mark when a colour change comes from 1 s before to 4 s after. Detected drops with no `drop` mark near them count as false, which includes smaller re-entries you didn't mark.

3. **Score from the terminal**, for example after changing the code:

   ```bash
   go run ./cmd/replay recordings/*.json
   ```

   It uses `tuning.json` if present (`--tuning` picks another file).

Replays run the whole pipeline from the audio, so they reflect any change to the code, and they are deterministic.

## Troubleshooting

- **No devices discovered** - Ensure PortAudio is installed and your user has permission to access the audio subsystem.
- **Capturing system audio on macOS** - Install a loopback driver such as [BlackHole](https://existential.audio/blackhole/), create a Multi-Output Device in Audio MIDI Setup with your speakers and BlackHole, set it as the system output, and pick `BlackHole 2ch` as the controller's input.
- **Bulb not found** - Enable "LAN Control" for the light in the Yeelight app, and keep it on the same network segment. On macOS, the terminal app needs Local Network access (System Settings → Privacy & Security → Local Network). Discovery can still miss a bulb occasionally; run it again or pass `--bulb <ip>`.
- **Bulb found once, then not after a power cut** - The router may have given it another IP address. Pass its hardware (MAC) address instead, `--bulb aa:bb:cc:dd:ee:ff` (Linux only, such as a Raspberry Pi): the controller looks it up on the local network when it connects, and again whenever the light stops answering where it was. The address is on the light's page in the router, or in `arp -an` while you know its IP.
- **Music mode times out** - The bulb connects back to the controller over TCP, so a firewall must allow incoming connections.
- **Flashes stop or lag for a few seconds** - Usually a weak Wi-Fi link to the bulb; moving the bulb or the router closer helps, and the controller recovers on its own. In the `--debug` log, a high `rtt_ms` or a climbing `held` count means the link is slow, and `strip not answering` means the bulb itself stopped responding.
- **Too sudden or too soft** - Raise `--softness` to make flashes swell and fade, and `--glide` to make colours drift.
- **Too much or too little going on** - `--punch` scales the flashes (`0.5` for a calmer light) and `--colour` how far the hue wanders. In the workbench, **Section change** sets how readily the colour changes with the music.
- **The light comes on with nothing playing** - The input's noise is above `--silence-db`. An analogue input such as a USB audio interface hisses or hums even when idle: set `--silence-db` about 10 dB above the level it reads with nothing playing, and below the quietest music. (A Behringer UCA222 idles at about -84 dBFS, so the default `-70` suits it.)

Enjoy the light show! 🎶💡
