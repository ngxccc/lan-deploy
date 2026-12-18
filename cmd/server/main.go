package main

import (
	"context"
	"log"
	"os"

	"lan-deploy/internal/app"
)

func main() {
	if err := app.RunServer(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		log.Fatal(err)
	}
}
