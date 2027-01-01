//go:build wasm && js && webclient

package main

import (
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
		c.playTone(660, 880, 0, 0.07, 0.04, "sine")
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
	gainParam.Call("linearRampToValueAtTime", peakGain, now+0.008)
	gainParam.Call("exponentialRampToValueAtTime", 0.0001, now+durSec)

	osc.Call("connect", gain)
	gain.Call("connect", ctx.Get("destination"))
	osc.Call("start", now)
	osc.Call("stop", now+durSec+0.015)
}

func (c *Client) playTurnChime() {
	c.playTone(523.25, 523.25, 0.00, 0.11, 0.065, "sine")
	c.playTone(659.25, 659.25, 0.085, 0.14, 0.065, "sine")
}

func (c *Client) playUrgentTick() {
	c.playTone(880, 740, 0, 0.05, 0.04, "triangle")
}

func (c *Client) playCardDeal() {
	c.playTone(380, 140, 0, 0.045, 0.032, "triangle")
}

func (c *Client) playCheckTap() {
	c.playTone(200, 115, 0.00, 0.045, 0.055, "sine")
	c.playTone(185, 110, 0.085, 0.045, 0.045, "sine")
}

func (c *Client) playChipSlide(stacks int) {
	if stacks < 1 {
		stacks = 1
	}
	if stacks > 3 {
		stacks = 3
	}
	for i := 0; i < stacks; i++ {
		delay := float64(i) * 0.072
		base := 2200.0 + float64(i)*140.0
		c.playTone(base, base*0.68, delay, 0.032, 0.038, "triangle")
	}
}

func (c *Client) playWinChime() {
	c.playTone(523.25, 523.25, 0.00, 0.12, 0.055, "sine")
	c.playTone(659.25, 659.25, 0.08, 0.12, 0.055, "sine")
	c.playTone(783.99, 783.99, 0.16, 0.20, 0.06, "sine")
}
