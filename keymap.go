package main

// evdevKey maps a Windows low-level keyboard event (virtual key, scan code,
// extended flag) to a Linux evdev key code. 0 means "do not forward".
// Physical keys are sent, so the PC's own keyboard layout decides the characters.
func evdevKey(vk, scan uint32, ext bool) uint16 {
	switch vk {
	case 0x90: // VK_NUMLOCK (shares scan 0x45 with Pause)
		return 69
	case 0x13: // VK_PAUSE
		return 119
	case 0x2C: // VK_SNAPSHOT (Print Screen)
		return 99
	}
	if scan&0x200 != 0 { // synthetic LCtrl that Windows sends with AltGr
		return 0
	}
	scan &= 0xFF
	if ext {
		if scan == 0x2A || scan == 0x36 { // synthetic shifts around navigation keys
			return 0
		}
		return extKeys[scan]
	}
	if scan >= 1 && scan <= 0x58 { // set-1 scan codes equal evdev codes here
		return uint16(scan)
	}
	switch {
	case scan >= 0x64 && scan <= 0x6E: // F13..F23
		return uint16(183 + scan - 0x64)
	case scan == 0x76: // F24
		return 194
	}
	if c, ok := oddKeys[scan]; ok {
		return c
	}
	return mediaByVK[vk] // some media keys arrive with scan code 0
}

var extKeys = map[uint32]uint16{
	0x1C: 96,  // keypad Enter
	0x1D: 97,  // right Ctrl
	0x35: 98,  // keypad /
	0x37: 99,  // Print Screen
	0x38: 100, // right Alt
	0x46: 119, // Ctrl+Break
	0x47: 102, // Home
	0x48: 103, // Up
	0x49: 104, // Page Up
	0x4B: 105, // Left
	0x4D: 106, // Right
	0x4F: 107, // End
	0x50: 108, // Down
	0x51: 109, // Page Down
	0x52: 110, // Insert
	0x53: 111, // Delete
	0x5B: 125, // left Win -> Super
	0x5C: 126, // right Win
	0x5D: 127, // Menu
	0x20: 113, // Mute
	0x2E: 114, // Volume down
	0x30: 115, // Volume up
	0x22: 164, // Play/Pause
	0x24: 166, // Stop
	0x10: 165, // Previous track
	0x19: 163, // Next track
	0x6A: 158, // Browser back
	0x69: 159, // Browser forward
	0x65: 217, // Search
	0x32: 172, // Home page
	0x6C: 155, // Mail
	0x21: 140, // Calculator
	// Power (0x5E) and Sleep (0x5F) are deliberately not forwarded.
}

var oddKeys = map[uint32]uint16{
	0x70: 93,  // Katakana/Hiragana
	0x73: 89,  // Ro
	0x79: 92,  // Henkan
	0x7B: 94,  // Muhenkan
	0x7D: 124, // Yen
}

var mediaByVK = map[uint32]uint16{
	0xAD: 113, 0xAE: 114, 0xAF: 115, // mute, vol-, vol+
	0xB0: 163, 0xB1: 165, 0xB2: 166, 0xB3: 164, // next, prev, stop, play/pause
}
