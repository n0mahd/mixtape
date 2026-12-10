import asyncio
import json
import math
import subprocess
import wave
from pathlib import Path

import edge_tts
import numpy as np
from scipy.signal import butter, filtfilt

FPS = 30
SR = 48000
VOICE = "en-US-ChristopherNeural"
RATE = "+15%"

SCENES_SPEC = [
    {
        "id": "hook",
        "lead_in": 0.40,
        "pad_after": 0.35,
        "text": "Today, we're introducing Mixtape — one place for your complete AI agent setup, with zero vendor lock-in.",
        "spoken": "Today, we're introducing Mixtape — one place for your complete AI agent setup, with zero vendor lock-in.",
    },
    {
        "id": "mental_model",
        "lead_in": 0.0,
        "pad_after": 0.38,
        "text": "Keep your skills, instructions, memory, hooks, MCP servers, and more in one private hub — and bring them to any harness like Claude Code, Codex, or Antigravity, across macOS, Linux, and Windows.",
        "spoken": "Keep your skills, instructions, memory, hooks, MCP servers, and more in one private hub — and bring them to any harness like Claude Code, Codex, or Antigravity, across macOS, Linux, and Windows.",
    },
    {
        "id": "edit_sync",
        "lead_in": 0.0,
        "pad_after": 0.38,
        "text": "Work from anywhere — your editor, a terminal, an agent, or the web UI. Every change commits to git, syncs with your hub, and updates every device.",
        "spoken": "Work from anywhere — your editor, a terminal, an agent, or the web U I. Every change commits to git, syncs with your hub, and updates every device.",
    },
    {
        "id": "manage_prune",
        "lead_in": 0.0,
        "pad_after": 0.38,
        "text": "As models improve, pruning old skills and instructions is simple. Toggle them per agent or delete them once, and Mixtape cleans them up everywhere.",
        "spoken": "As models improve, pruning old skills and instructions is simple. Toggle them per agent or delete them once, and Mixtape cleans them up everywhere.",
    },
    {
        "id": "secrets",
        "lead_in": 0.0,
        "pad_after": 0.36,
        "text": "Your MCP secrets stay encrypted in your hub's keystore — secured and never exposed to other services.",
        "spoken": "Your MCP secrets stay encrypted in your hub's keystore — secured and never exposed to other services.",
    },
    {
        "id": "switch_seconds",
        "lead_in": 0.0,
        "pad_after": 0.38,
        "text": "Switch harnesses or machines in seconds — bringing your skills, rules, memory, hooks, and MCPs in a single command.",
        "spoken": "Switch harnesses or machines in seconds — bringing your skills, rules, memory, hooks, and MCPs in a single command.",
    },
    {
        "id": "belief",
        "lead_in": 0.0,
        "pad_after": 0.38,
        "text": "Models will keep changing. Your workflow shouldn't start over. Own your setup. Record once, play everywhere.",
        "spoken": "Models will keep changing. Your workflow shouldn't start over. Own your setup. Record once, play everywhere.",
    },
    {
        "id": "cta",
        "lead_in": 0.0,
        "pad_after": 0.40,
        "text": "Mixtape is free, open source, self-hosted, and works offline. Get started at mixtapeai.dev.",
        "spoken": "Mixtape is free, open source, self-hosted, and works offline. Get started at mixtape A I dot dev.",
    },
]

OUTRO_SECONDS = 3.5


def read_wav_mono(path: Path) -> np.ndarray:
    with wave.open(str(path), "rb") as wf:
        assert wf.getframerate() == SR
        frames = wf.readframes(wf.getnframes())
        arr = np.frombuffer(frames, dtype=np.int16).astype(np.float32) / 32768.0
        if wf.getnchannels() == 2:
            arr = arr.reshape(-1, 2).mean(axis=1)
        return arr


def write_wav_stereo(path: Path, left: np.ndarray, right: np.ndarray | None = None):
    if right is None:
        right = left
    n = min(len(left), len(right))
    stereo = np.stack([left[:n], right[:n]], axis=1)
    stereo = np.clip(stereo, -0.98, 0.98)
    pcm = (stereo * 32767.0).astype(np.int16)
    with wave.open(str(path), "wb") as wf:
        wf.setnchannels(2)
        wf.setsampwidth(2)
        wf.setframerate(SR)
        wf.writeframes(pcm.tobytes())


async def synth_scene(idx: int, spoken_text: str, tmp_dir: Path):
    mp3_path = tmp_dir / f"scene_{idx:02d}.mp3"
    wav_path = tmp_dir / f"scene_{idx:02d}.wav"
    for attempt in range(4):
        try:
            comm = edge_tts.Communicate(spoken_text, VOICE, rate=RATE)
            with open(mp3_path, "wb") as f:
                async for chunk in comm.stream():
                    if chunk["type"] == "audio":
                        f.write(chunk["data"])
            break
        except Exception:
            if attempt == 3:
                raise
            await asyncio.sleep(1.0 + attempt)
    await asyncio.sleep(0.25)

    subprocess.run(
        [
            "ffmpeg",
            "-y",
            "-v",
            "error",
            "-i",
            str(mp3_path),
            "-ar",
            str(SR),
            "-ac",
            "1",
            "-c:a",
            "pcm_s16le",
            str(wav_path),
        ],
        check=True,
    )
    audio = read_wav_mono(wav_path)
    thresh = 0.008
    nz = np.where(np.abs(audio) > thresh)[0]
    if len(nz) > 0:
        start_i = max(0, int(nz[0]) - int(0.03 * SR))
        end_i = min(len(audio), int(nz[-1]) + int(0.08 * SR))
    else:
        start_i, end_i = 0, len(audio)
    trimmed = audio[start_i:end_i]
    fade = min(int(0.008 * SR), len(trimmed) // 4)
    if fade > 0:
        trimmed[:fade] *= np.linspace(0, 1, fade, dtype=np.float32)
        trimmed[-fade:] *= np.linspace(1, 0, fade, dtype=np.float32)
    return trimmed


def build_captions(scene_start_s: float, speech_dur_s: float, text: str, max_chars: int = 44):
    tokens = text.strip().split()
    if not tokens:
        return []
    chunks = []
    cur = []
    cur_len = 0
    for tok in tokens:
        if cur and (
            cur_len + len(tok) + 1 > max_chars
            or len(cur) >= 7
            or (cur[-1].endswith((".", "—", ";", "?")) and len(cur) >= 2)
        ):
            chunks.append(" ".join(cur))
            cur = [tok]
            cur_len = len(tok)
        else:
            cur.append(tok)
            cur_len += len(tok) + (1 if cur_len else 0)
    if cur:
        chunks.append(" ".join(cur))

    weights = [
        sum(c.isalnum() for c in ch)
        + ch.count(",") * 3
        + ch.count(".") * 6
        + ch.count("—") * 5
        + ch.count(";") * 5
        + 4
        for ch in chunks
    ]
    tot = max(1, sum(weights))
    captions = []
    t = scene_start_s
    for ch, w in zip(chunks, weights):
        dur = speech_dur_s * (w / tot)
        captions.append(
            {
                "text": ch,
                "startFrame": int(round(t * FPS)),
                "endFrame": int(round((t + dur) * FPS)) - 1,
            }
        )
        t += dur
    return captions


def lowpass(sig: np.ndarray, cutoff_hz: float, order: int = 4) -> np.ndarray:
    b, a = butter(order, cutoff_hz / (SR * 0.5), btype="low")
    return filtfilt(b, a, sig).astype(np.float32)


def synth_80s_music(total_s: float, vo_mono: np.ndarray) -> tuple[np.ndarray, np.ndarray]:
    n = int(math.ceil(total_s * SR))
    t = np.arange(n, dtype=np.float32) / SR

    bpm = 112.0
    beat_s = 60.0 / bpm
    bar_s = beat_s * 4.0
    chord_s = bar_s * 2.0

    chords = [
        (73.42, [146.83, 220.00, 261.63, 329.63, 349.23], [293.66, 349.23, 440.00, 523.25, 659.25, 523.25, 440.00, 349.23]),
        (58.27, [116.54, 174.61, 220.00, 293.66, 349.23], [233.08, 293.66, 349.23, 440.00, 587.33, 440.00, 349.23, 293.66]),
        (87.31, [174.61, 220.00, 261.63, 329.63, 349.23], [261.63, 329.63, 349.23, 440.00, 523.25, 440.00, 349.23, 329.63]),
        (65.41, [130.81, 196.00, 246.94, 293.66, 329.63], [261.63, 293.66, 329.63, 392.00, 523.25, 392.00, 329.63, 293.66]),
    ]

    pad_l = np.zeros(n, dtype=np.float32)
    pad_r = np.zeros(n, dtype=np.float32)
    bass = np.zeros(n, dtype=np.float32)
    arp_l = np.zeros(n, dtype=np.float32)
    arp_r = np.zeros(n, dtype=np.float32)
    drums_l = np.zeros(n, dtype=np.float32)
    drums_r = np.zeros(n, dtype=np.float32)

    flutter = 1.0 + 0.0018 * np.sin(2 * np.pi * 0.65 * t)
    num_chords = int(math.ceil(total_s / chord_s))
    for ci in range(num_chords):
        s0 = int(ci * chord_s * SR)
        s1 = min(n, int((ci + 1) * chord_s * SR))
        if s0 >= n:
            break
        seg_t = t[s0:s1]
        env = np.ones(s1 - s0, dtype=np.float32)
        att = min(int(0.18 * SR), len(env) // 4)
        rel = min(int(0.22 * SR), len(env) // 4)
        env[:att] = np.linspace(0.0, 1.0, att, dtype=np.float32)
        env[-rel:] = np.linspace(1.0, 0.0, rel, dtype=np.float32)

        _, pad_notes, _ = chords[ci % len(chords)]
        pl = np.zeros(s1 - s0, dtype=np.float32)
        pr = np.zeros(s1 - s0, dtype=np.float32)
        for j, freq in enumerate(pad_notes):
            ph_l = 2 * np.pi * freq * 0.9975 * seg_t * flutter[s0:s1]
            ph_r = 2 * np.pi * freq * 1.0025 * seg_t * flutter[s0:s1]
            wave_l = 0.55 * np.sin(ph_l) + 0.25 * np.sin(2 * ph_l) + 0.13 * np.sin(3 * ph_l) + 0.07 * np.sin(4 * ph_l)
            wave_r = 0.55 * np.sin(ph_r) + 0.25 * np.sin(2 * ph_r) + 0.13 * np.sin(3 * ph_r) + 0.07 * np.sin(4 * ph_r)
            pan = 0.35 + 0.3 * ((j % 3) / 2.0)
            pl += wave_l * (1.0 - pan * 0.35)
            pr += wave_r * (0.65 + pan * 0.35)
        pad_l[s0:s1] += (pl / len(pad_notes)) * env * 0.30
        pad_r[s0:s1] += (pr / len(pad_notes)) * env * 0.30

    pad_l = lowpass(pad_l, 1350.0)
    pad_r = lowpass(pad_r, 1350.0)

    eighth_s = beat_s / 2.0
    num_eighths = int(math.ceil(total_s / eighth_s))
    for ei in range(num_eighths):
        t0 = ei * eighth_s
        if t0 >= total_s - 2.0:
            break
        s0 = int(t0 * SR)
        dur_i = min(n - s0, int(eighth_s * 0.88 * SR))
        if dur_i <= 16:
            continue
        ci = int(t0 // chord_s) % len(chords)
        b_freq = chords[ci][0] * (2.0 if ei % 8 == 6 else 1.0)
        st = np.arange(dur_i, dtype=np.float32) / SR
        env = np.exp(-st * 7.5) * np.minimum(1.0, st / 0.008)
        ph = 2 * np.pi * b_freq * st
        bass[s0 : s0 + dur_i] += (0.65 * np.sin(ph) + 0.30 * np.sin(2 * ph) + 0.14 * np.sin(3 * ph)) * env * 0.34

    bass = lowpass(bass, 420.0)

    for ei in range(num_eighths):
        t0 = ei * eighth_s
        if t0 >= total_s - 1.4:
            break
        s0 = int(t0 * SR)
        dur_i = min(n - s0, int(eighth_s * 1.45 * SR))
        if dur_i <= 16:
            continue
        ci = int(t0 // chord_s) % len(chords)
        freq = chords[ci][2][ei % 8]
        st = np.arange(dur_i, dtype=np.float32) / SR
        env = np.exp(-st * 9.0) * np.minimum(1.0, st / 0.005)
        ph = 2 * np.pi * freq * st
        pluck = np.sin(ph + 0.6 * np.exp(-st * 18.0) * np.sin(2 * ph)) * 0.7 + 0.3 * np.sin(2 * ph)
        pan_l = 0.72 if ei % 2 == 0 else 0.38
        pan_r = 0.38 if ei % 2 == 0 else 0.72
        arp_l[s0 : s0 + dur_i] += pluck * env * 0.13 * pan_l
        arp_r[s0 : s0 + dur_i] += pluck * env * 0.13 * pan_r

    arp_l = lowpass(arp_l, 2600.0)
    arp_r = lowpass(arp_r, 2600.0)

    rng = np.random.default_rng(1984)
    num_beats = int(math.ceil(total_s / beat_s))
    for bi in range(num_beats):
        t0 = bi * beat_s
        if t0 >= total_s - 2.3:
            break
        s0 = int(t0 * SR)
        if bi % 4 in (0, 2):
            klen = min(n - s0, int(0.18 * SR))
            kt = np.arange(klen, dtype=np.float32) / SR
            kphase = 2 * np.pi * np.cumsum(46.0 + 95.0 * np.exp(-kt * 32.0)) / SR
            k = np.sin(kphase) * np.exp(-kt * 18.0) * np.minimum(1.0, kt / 0.003) * 0.28
            drums_l[s0 : s0 + klen] += k
            drums_r[s0 : s0 + klen] += k
        else:
            slen = min(n - s0, int(0.16 * SR))
            st = np.arange(slen, dtype=np.float32) / SR
            noise = rng.standard_normal(slen).astype(np.float32)
            body = np.sin(2 * np.pi * (185.0 * np.exp(-st * 14.0)) * st) * np.exp(-st * 22.0)
            gate_env = np.where(st < 0.095, np.exp(-st * 10.0), np.exp(-(st - 0.095) * 60.0) * math.exp(-0.95))
            sn = (0.35 * body + 0.45 * noise * gate_env) * 0.14
            drums_l[s0 : s0 + slen] += sn
            drums_r[s0 : s0 + slen] += sn * 0.96

    for ei in range(num_eighths):
        t0 = ei * eighth_s
        if t0 >= total_s - 2.3:
            break
        s0 = int(t0 * SR)
        hlen = min(n - s0, int(0.045 * SR))
        ht = np.arange(hlen, dtype=np.float32) / SR
        hat = rng.standard_normal(hlen).astype(np.float32) * np.exp(-ht * 75.0) * 0.042 * (1.0 if ei % 2 == 0 else 0.55)
        drums_l[s0 : s0 + hlen] += hat * 0.85
        drums_r[s0 : s0 + hlen] += hat * 1.15

    drums_l = lowpass(drums_l, 7500.0)
    drums_r = lowpass(drums_r, 7500.0)

    mix_l = pad_l + bass + arp_l + drums_l
    mix_r = pad_r + bass + arp_r + drums_r

    vo_pad = np.zeros(n, dtype=np.float32)
    vo_pad[: min(n, len(vo_mono))] = np.abs(vo_mono[: min(n, len(vo_mono))])
    win = int(0.22 * SR)
    vo_env = np.convolve(vo_pad, np.ones(win, dtype=np.float32) / win, mode="same")
    duck = np.clip(0.72 - vo_env * 4.5, 0.30, 0.72).astype(np.float32)

    fade_in = min(n, int(0.30 * SR))
    duck[:fade_in] *= np.linspace(0.30, 1.0, fade_in, dtype=np.float32)
    fade_out = min(n, int(1.6 * SR))
    duck[-fade_out:] *= np.linspace(1.0, 0.0, fade_out, dtype=np.float32)

    return (mix_l * duck * 0.64).astype(np.float32), (mix_r * duck * 0.64).astype(np.float32)


def add_sfx_click(buf: np.ndarray, t_s: float, pitch: float = 900.0, amp: float = 0.22):
    s0 = int(t_s * SR)
    dur = int(0.035 * SR)
    if s0 < 0 or s0 + dur >= len(buf):
        return
    st = np.arange(dur, dtype=np.float32) / SR
    click = np.sin(2 * np.pi * pitch * np.exp(-st * 45.0) * st) * np.exp(-st * 110.0)
    thump = np.sin(2 * np.pi * 140.0 * st) * np.exp(-st * 85.0) * 0.7
    buf[s0 : s0 + dur] += (click + thump) * amp


def add_sfx_cassette_clunk(buf: np.ndarray, t_s: float, amp: float = 0.28):
    add_sfx_click(buf, t_s, pitch=520.0, amp=amp * 0.85)
    add_sfx_click(buf, t_s + 0.055, pitch=1180.0, amp=amp * 0.60)


def add_sfx_chime(buf: np.ndarray, t_s: float, freqs=(523.25, 659.25, 783.99), amp: float = 0.14):
    s0 = int(t_s * SR)
    dur = int(0.42 * SR)
    if s0 < 0 or s0 + dur >= len(buf):
        return
    st = np.arange(dur, dtype=np.float32) / SR
    sig = np.zeros(dur, dtype=np.float32)
    for i, f in enumerate(freqs):
        delay = int(i * 0.038 * SR)
        if delay < dur:
            dt = st[: dur - delay]
            env = np.exp(-dt * 8.5) * np.minimum(1.0, dt / 0.006)
            sig[delay:] += (0.75 * np.sin(2 * np.pi * f * dt) + 0.25 * np.sin(4 * np.pi * f * dt)) * env
    buf[s0 : s0 + dur] += sig * (amp / len(freqs))


def add_sfx_whoosh(buf: np.ndarray, t_s: float, dur_s: float = 0.28, amp: float = 0.13):
    s0 = int(t_s * SR)
    dur = int(dur_s * SR)
    if s0 < 0 or s0 + dur >= len(buf):
        return
    rng = np.random.default_rng(int(t_s * 1000) + 7)
    st = np.arange(dur, dtype=np.float32) / SR
    noise = lowpass(rng.standard_normal(dur).astype(np.float32), 1800.0)
    env = np.sin(np.pi * (st / dur_s)) ** 1.5
    sweep = np.sin(2 * np.pi * (220.0 + 420.0 * (st / dur_s)) * st) * 0.20
    buf[s0 : s0 + dur] += (noise * 0.65 + sweep) * env * amp


def synth_sfx(total_s: float, scenes: list[dict]) -> np.ndarray:
    n = int(math.ceil(total_s * SR))
    buf = np.zeros(n, dtype=np.float32)
    by_id = {s["id"]: s for s in scenes}

    # Subtle play-engage click on intro
    add_sfx_click(buf, 0.14, pitch=760.0, amp=0.22)

    s1 = by_id["mental_model"]["startSec"]
    add_sfx_whoosh(buf, s1 + 0.08, 0.28, amp=0.12)

    s2 = by_id["edit_sync"]["startSec"]
    d2 = by_id["edit_sync"]["durationSec"]
    add_sfx_click(buf, s2 + 0.45, 980.0, 0.18)
    add_sfx_chime(buf, s2 + d2 * 0.50, (440.0, 587.33, 880.0), 0.15)

    s3 = by_id["manage_prune"]["startSec"]
    d3 = by_id["manage_prune"]["durationSec"]
    add_sfx_click(buf, s3 + d3 * 0.36, 1100.0, 0.18)
    add_sfx_click(buf, s3 + d3 * 0.56, 860.0, 0.18)
    add_sfx_whoosh(buf, s3 + d3 * 0.62, 0.32, amp=0.14)

    s4 = by_id["secrets"]["startSec"]
    d4 = by_id["secrets"]["durationSec"]
    add_sfx_cassette_clunk(buf, s4 + d4 * 0.55, amp=0.22)
    add_sfx_chime(buf, s4 + d4 * 0.60, (392.0, 523.25, 659.25), 0.14)

    s5 = by_id["switch_seconds"]["startSec"]
    d5 = by_id["switch_seconds"]["durationSec"]
    add_sfx_cassette_clunk(buf, s5 + 0.35, amp=0.24)
    add_sfx_chime(buf, s5 + d5 * 0.78, (523.25, 659.25, 783.99, 1046.5), 0.15)

    s6 = by_id["belief"]["startSec"]
    d6 = by_id["belief"]["durationSec"]
    add_sfx_click(buf, s6 + 0.10, 720.0, 0.15)
    add_sfx_chime(buf, s6 + d6 * 0.72, (440.0, 523.25, 659.25), 0.13)

    s7 = by_id["cta"]["startSec"]
    add_sfx_click(buf, s7 + 0.12, 980.0, 0.16)

    s8 = by_id["end_card"]["startSec"]
    add_sfx_cassette_clunk(buf, s8 + 0.18, amp=0.24)
    add_sfx_chime(buf, s8 + 0.42, (293.66, 440.0, 523.25, 659.25), 0.18)

    return buf


async def main():
    root = Path(__file__).resolve().parent.parent
    tmp_dir = root / "tmp_tts"
    tmp_dir.mkdir(exist_ok=True)
    audio_dir = root / "public" / "audio"
    audio_dir.mkdir(parents=True, exist_ok=True)

    segments = []
    scenes_meta = []
    all_captions = []
    cursor_s = 0.0

    for idx, spec in enumerate(SCENES_SPEC):
        audio = await synth_scene(idx, spec["spoken"], tmp_dir)
        lead_in = spec["lead_in"]
        pad_after = spec["pad_after"]
        scene_start_s = cursor_s
        speech_start_s = cursor_s + lead_in
        speech_dur_s = len(audio) / SR
        scene_dur_s = lead_in + speech_dur_s + pad_after

        if lead_in > 0:
            segments.append(np.zeros(int(round(lead_in * SR)), dtype=np.float32))
        segments.append(audio)
        if pad_after > 0:
            segments.append(np.zeros(int(round(pad_after * SR)), dtype=np.float32))

        dur_frames = int(round(scene_dur_s * FPS))
        scenes_meta.append(
            {
                "id": spec["id"],
                "startSec": round(scene_start_s, 3),
                "durationSec": round(scene_dur_s, 3),
                "startFrame": 0,
                "durationInFrames": dur_frames,
                "text": spec["text"],
            }
        )
        all_captions.extend(build_captions(speech_start_s, speech_dur_s, spec["text"]))
        cursor_s += scene_dur_s

    scenes_meta.append(
        {
            "id": "end_card",
            "startSec": round(cursor_s, 3),
            "durationSec": OUTRO_SECONDS,
            "startFrame": 0,
            "durationInFrames": int(round(OUTRO_SECONDS * FPS)),
            "text": "",
        }
    )
    segments.append(np.zeros(int(round(OUTRO_SECONDS * SR)), dtype=np.float32))

    cur_f = 0
    for s in scenes_meta:
        s["startFrame"] = cur_f
        cur_f += s["durationInFrames"]
    total_frames = cur_f
    total_s = total_frames / FPS

    vo_mono = np.concatenate(segments)
    target_samples = int(round(total_s * SR))
    if len(vo_mono) < target_samples:
        vo_mono = np.pad(vo_mono, (0, target_samples - len(vo_mono)))
    else:
        vo_mono = vo_mono[:target_samples]

    peak = np.max(np.abs(vo_mono)) + 1e-6
    vo_mono = (vo_mono / peak * 0.84).astype(np.float32)

    music_l, music_r = synth_80s_music(total_s, vo_mono)
    sfx_mono = synth_sfx(total_s, scenes_meta)

    n = min(len(vo_mono), len(music_l), len(music_r), len(sfx_mono))
    vo_mono = vo_mono[:n]
    music_l = music_l[:n]
    music_r = music_r[:n]
    sfx_mono = sfx_mono[:n]

    write_wav_stereo(audio_dir / "voiceover.wav", vo_mono, vo_mono)
    write_wav_stereo(audio_dir / "music.wav", music_l, music_r)
    write_wav_stereo(audio_dir / "sfx.wav", sfx_mono, sfx_mono)

    master_l = np.tanh((vo_mono * 0.96 + music_l * 0.62 + sfx_mono * 0.68) * 0.92)
    master_r = np.tanh((vo_mono * 0.96 + music_r * 0.62 + sfx_mono * 0.68) * 0.92)
    write_wav_stereo(audio_dir / "master.wav", master_l, master_r)

    timing_ts = root / "src" / "timing.ts"
    scenes_obj = {s["id"]: s for s in scenes_meta}
    ts_content = (
        "// Auto-generated by scripts/generate_audio.py — exact voiceover-synced timing\n"
        f"export const FPS = {FPS};\n"
        f"export const TOTAL_FRAMES = {total_frames};\n"
        f"export const TOTAL_SECONDS = {total_s:.3f};\n\n"
        "export interface SceneTiming {\n"
        "  id: string;\n"
        "  startSec: number;\n"
        "  durationSec: number;\n"
        "  startFrame: number;\n"
        "  durationInFrames: number;\n"
        "  text: string;\n"
        "}\n\n"
        "export interface CaptionChunk {\n"
        "  text: string;\n"
        "  startFrame: number;\n"
        "  endFrame: number;\n"
        "}\n\n"
        f"export const SCENES: Record<string, SceneTiming> = {json.dumps(scenes_obj, indent=2, ensure_ascii=False)};\n\n"
        f"export const SCENE_LIST: SceneTiming[] = {json.dumps(scenes_meta, indent=2, ensure_ascii=False)};\n\n"
        f"export const CAPTIONS: CaptionChunk[] = {json.dumps(all_captions, indent=2, ensure_ascii=False)};\n"
    )
    timing_ts.write_text(ts_content)
    print(f"Generated v2 audio & timing: {total_s:.2f}s ({total_frames} frames @ {FPS}fps), {len(all_captions)} captions")
    for s in scenes_meta:
        print(f"  {s['id']:15s}  {s['startSec']:5.2f}s -> {s['startSec']+s['durationSec']:5.2f}s  ({s['durationInFrames']}f)")


if __name__ == "__main__":
    asyncio.run(main())
