// Demo: run tweak-server in one terminal, this in another with -tags tweak,
// then edit the literals below and save — the output follows.
//
//	go run ./cmd/tweak-server -root .
//	go run -tags tweak ./examples/native
package main

import (
	"fmt"
	"time"

	tweak "example.com/tweak"
)

type Physics struct {
	Gravity float64
	JumpVel float64
}

// Package-level tunable: a live handle, read with .Get() anywhere.
var worldName = tweak.New("overworld")

func main() {
	for {
		speed := tweak.Get(1.5)
		title := tweak.Get("hello tweak")
		lives := tweak.Get(3)
		phys := Physics{
			Gravity: tweak.Get(9.8),
			JumpVel: tweak.Get(-4.2),
		}
		fmt.Printf("world=%q speed=%v title=%q lives=%d gravity=%v jump=%v\n",
			worldName.Get(), speed, title, lives, phys.Gravity, phys.JumpVel)
		time.Sleep(400 * time.Millisecond)
	}
}
