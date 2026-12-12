package main

import (
	"context"
	"os"

	"github.com/arthurdaquinosilva/quarry/internal/doctor"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
)

// runDoctor prints the checks of connecting to p, and returns the exit
// code: 0 when it works, 1 when a step fails.
func runDoctor(p profile.Profile, password string) int {
	r := doctor.Run(context.Background(), p, password, doctor.Env{})
	r.Print(os.Stdout, version)
	if r.OK() {
		return 0
	}
	return 1
}
