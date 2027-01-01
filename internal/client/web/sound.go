//go:build wasm && js && webclient

package main

import (
	"math/rand"
	"syscall/js"
)

const muteStorageKey = "gopoker_sound_muted"

func (c *Client) initSound() {
	defer func() { _ = recover() }()
	ls := js.Global().Get("localStorage")
	if !ls.IsUndefined() && !ls.IsNull() {
		v := ls.Call("getItem", muteStorageKey)
		if !v.IsNull() && !v.IsUndefined() && v.String() == "1" {
			c.soundMuted = true
		}
	}
	c.syncMuteButtonUI()

	unlock := js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		if !c.soundMuted {
			c.ensureAudioCtx()
		}
		return nil
	})
	js.Global().Get("window").Call("addEventListener", "pointerdown", unlock, map[string]interface{}{"passive": true})
	js.Global().Get("window").Call("addEventListener", "keydown", unlock, map[string]interface{}{"passive": true})
}

func (c *Client) syncMuteButtonUI() {
	if c.muteSoundButton.IsNull() || c.muteSoundButton.IsUndefined() {
		return
	}
	if c.soundMuted {
		c.muteSoundButton.Set("textContent", "Muted")
		c.muteSoundButton.Get("classList").Call("add", "muted-btn")
	} else {
		c.muteSoundButton.Set("textContent", "Sound")
		c.muteSoundButton.Get("classList").Call("remove", "muted-btn")
	}
}

func (c *Client) toggleMute(this js.Value, args []js.Value) interface{} {
	c.soundMuted = !c.soundMuted
	c.syncMuteButtonUI()
	func() {
		defer func() { _ = recover() }()
		ls := js.Global().Get("localStorage")
		if !ls.IsUndefined() && !ls.IsNull() {
			if c.soundMuted {
				ls.Call("setItem", muteStorageKey, "1")
			} else {
				ls.Call("setItem", muteStorageKey, "0")
			}
		}
	}()
	if !c.soundMuted {
		c.playTone(580, 740, 0, 0.065, 0.03, "sine")
	}
	return nil
}

func (c *Client) ensureAudioCtx() js.Value {
	if c.soundMuted {
		return js.Undefined()
	}
	defer func() { _ = recover() }()
	if c.audioCtx.IsUndefined() || c.audioCtx.IsNull() {
		ctor := js.Global().Get("AudioContext")
		if ctor.IsUndefined() || ctor.IsNull() {
			ctor = js.Global().Get("webkitAudioContext")
		}
		if ctor.IsUndefined() || ctor.IsNull() {
			return js.Undefined()
		}
		c.audioCtx = ctor.New()
	}
	if !c.audioCtx.IsUndefined() && !c.audioCtx.IsNull() {
		if c.audioCtx.Get("state").String() == "suspended" {
			c.audioCtx.Call("resume")
		}
	}
	return c.audioCtx
}

func (c *Client) ensureNoiseBuffer(ctx js.Value) js.Value {
	if !c.noiseBuf.IsUndefined() && !c.noiseBuf.IsNull() {
		return c.noiseBuf
	}
	defer func() { _ = recover() }()
	sampleRate := ctx.Get("sampleRate").Float()
	if sampleRate <= 0 {
		sampleRate = 44100
	}
	length := int(sampleRate * 0.45)
	buf := ctx.Call("createBuffer", 1, length, sampleRate)
	ch := buf.Call("getChannelData", 0)
	// Warm filtered noise (gentle 1-pole smoothing removes harsh digital fizz).
	var lp float64
	for i := 0; i < length; i++ {
		white := rand.Float64()*2.0 - 1.0
		lp = 0.68*lp + 0.32*white
		ch.SetIndex(i, lp)
	}
	c.noiseBuf = buf
	return buf
}

func (c *Client) playNoiseBurst(delaySec, durSec, centerFreq, qVal, peakGain float64) {
	if c.soundMuted {
		return
	}
	defer func() { _ = recover() }()
	ctx := c.ensureAudioCtx()
	if ctx.IsUndefined() || ctx.IsNull() {
		return
	}
	buf := c.ensureNoiseBuffer(ctx)
	if buf.IsUndefined() || buf.IsNull() {
		return
	}

	now := ctx.Get("currentTime").Float() + delaySec
	src := ctx.Call("createBufferSource")
	src.Set("buffer", buf)

	filter := ctx.Call("createBiquadFilter")
	filter.Set("type", "bandpass")
	filter.Get("frequency").Call("setValueAtTime", centerFreq, now)
	filter.Get("Q").Call("setValueAtTime", qVal, now)

	gain := ctx.Call("createGain")
	attack := durSec * 0.22
	if attack < 0.004 {
		attack = 0.004
	}
	if attack > 0.03 {
		attack = 0.03
	}
	gp := gain.Get("gain")
	gp.Call("setValueAtTime", 0.0001, now)
	gp.Call("linearRampToValueAtTime", peakGain, now+attack)
	gp.Call("exponentialRampToValueAtTime", 0.0001, now+durSec)

	src.Call("connect", filter)
	filter.Call("connect", gain)
	gain.Call("connect", ctx.Get("destination"))
	src.Call("start", now)
	src.Call("stop", now+durSec+0.02)
}

func (c *Client) playTone(freqStart, freqEnd, delaySec, durSec, peakGain float64, wave string) {
	if c.soundMuted {
		return
	}
	defer func() { _ = recover() }()
	ctx := c.ensureAudioCtx()
	if ctx.IsUndefined() || ctx.IsNull() {
		return
	}
	now := ctx.Get("currentTime").Float() + delaySec
	osc := ctx.Call("createOscillator")
	gain := ctx.Call("createGain")

	osc.Set("type", wave)
	freqParam := osc.Get("frequency")
	freqParam.Call("setValueAtTime", freqStart, now)
	if freqEnd > 0 && freqEnd != freqStart {
		freqParam.Call("exponentialRampToValueAtTime", freqEnd, now+durSec)
	}

	gainParam := gain.Get("gain")
	gainParam.Call("setValueAtTime", 0.0001, now)
	gainParam.Call("linearRampToValueAtTime", peakGain, now+0.006)
	gainParam.Call("exponentialRampToValueAtTime", 0.0001, now+durSec)

	osc.Call("connect", gain)
	gain.Call("connect", ctx.Get("destination"))
	osc.Call("start", now)
	osc.Call("stop", now+durSec+0.015)
}

func (c *Client) playTurnChime() {
	c.playTone(523.25, 523.25, 0.00, 0.11, 0.055, "sine")
	c.playTone(659.25, 659.25, 0.085, 0.14, 0.055, "sine")
}

func (c *Client) playUrgentTick() {
	c.playTone(760, 640, 0, 0.045, 0.032, "sine")
}

func (c *Client) playCardDeal() {
	// Soft paper-on-felt brush instead of a tonal beep.
	c.playNoiseBurst(0, 0.045, 920, 1.1, 0.018)
}

func (c *Client) playCheckTap() {
	c.playTone(175, 102, 0.00, 0.045, 0.045, "sine")
	c.playTone(165, 98, 0.085, 0.045, 0.038, "sine")
}

// playChipSlide synthesizes a quiet, physical clay-chips-on-felt sound:
// a warm low-mid felt brush layered with soft weighted clay knocks as stacks settle.
func (c *Client) playChipSlide(stacks int) {
	if stacks < 1 {
		stacks = 1
	}
	if stacks > 4 {
		stacks = 4
	}
	// 1. Soft baize/felt glide (longer and slightly deeper for heavier multi-stack slides)
	glideDur := 0.11 + float64(stacks-1)*0.042
	glideFreq := 490.0 - float64(stacks-1)*35.0
	glideGain := 0.016 + float64(stacks-1)*0.003
	c.playNoiseBurst(0.0, glideDur, glideFreq, 0.85, glideGain)

	// 2. Weighty, muted clay settle taps (low body thud + damped ceramic noise, never chirpy)
	clacks := stacks
	if clacks > 3 {
		clacks = 3
	}
	for i := 0; i < clacks; i++ {
		d := 0.055 + float64(i)*0.068
		// Subtle low-end clay weight
		c.playTone(148.0-float64(i)*8.0, 86.0, d, 0.032, 0.018, "sine")
		// Damped dry clay contact click (filtered noise, no tonal sweep)
		c.playNoiseBurst(d, 0.022, 1180.0+float64(i)*90.0, 3.0, 0.014)
	}
}

func (c *Client) playWinChime() {
	c.playTone(523.25, 523.25, 0.00, 0.12, 0.045, "sine")
	c.playTone(659.25, 659.25, 0.08, 0.12, 0.045, "sine")
	c.playTone(783.99, 783.99, 0.16, 0.19, 0.05, "sine")
}
