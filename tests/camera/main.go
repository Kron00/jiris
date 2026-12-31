// Command camera shows a picture as an RTSP camera, for tests/vm-install.sh. The login is in internal/testcam.
//
//	go run ./tests/camera 127.0.0.1:5540 -re -f lavfi -i testsrc2=size=640x360:rate=10
package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Kron00/jiris/internal/testcam"
)

func main() {
	camera, err := testcam.Open(os.Args[1], "libx264", "", os.Args[2:]...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "camera:", err)
		os.Exit(1)
	}
	end := make(chan os.Signal, 1)
	signal.Notify(end, syscall.SIGINT, syscall.SIGTERM)
	<-end
	camera.Stop()
}
