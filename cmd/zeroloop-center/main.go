// Command zeroloop-center serves the Center UI and node endpoints.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/akzj/zeroloop/internal/center"
	"github.com/akzj/zeroloop/internal/telemetry"
	"github.com/gin-gonic/gin"
)

func main() {
	telemetry.Configure("center")
	path := flag.String("config", "", "required local development configuration")
	webDir := flag.String("web-dir", "", "optional filesystem SPA directory; overrides the embedded UI")
	flag.Parse()
	if *path == "" || flag.NArg() != 0 {
		log.Fatal("-config is required; no positional arguments")
	}
	if os.Getenv("GIN_MODE") == "" {
		gin.SetMode(gin.ReleaseMode)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := center.Run(ctx, *path, *webDir); err != nil {
		log.Fatal(err)
	}
}
