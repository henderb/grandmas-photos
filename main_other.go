//go:build !windows

package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
)

// Away from Windows this runs in a browser, for development.
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	dir := dataDir()
	openLog(dir)
	listen := os.Getenv("LISTEN")
	if listen == "" {
		listen = "127.0.0.1:0"
	}
	url, stop, err := serve(ctx, dir, listen)
	if err != nil {
		log.Fatal(err)
	}
	markEngine(dir)
	fmt.Println(url)
	<-ctx.Done()
	stop()
}
