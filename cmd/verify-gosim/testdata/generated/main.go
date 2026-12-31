// This host is compiled normally. The only translated package is the one
// containing TestStaleUpdate; Verify itself runs outside the simulation.
package main

import (
	"log"
	"os"

	"github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/gen"
	sim "github.com/nhlmg93/verify/hosts/go/gosim"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("expected a translated test binary path")
	}
	cfg := sim.Config{Binary: os.Args[1], TestName: "TestStaleUpdate"}
	if err := host.Serve(cfg.ModelWithInput(gen.Int(1, 6))); err != nil {
		log.Fatal(err)
	}
}
