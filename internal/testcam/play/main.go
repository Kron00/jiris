// Command play shows a video file as a camera, again and again, to try JIris without a real one:
//
//	go run ./internal/testcam/play 127.0.0.1:5540 street.mp4
//
// Without a file it shows a test picture. The login is in the package testcam.
package main

import (
	"fmt"
	"os"
	"os/signal"

	"github.com/Kron00/jiris/internal/testcam"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "play ADDRESS [FILE]")
		os.Exit(2)
	}
	input := []string{"-re", "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=10"}
	if len(os.Args) > 2 {
		input = []string{"-re", "-stream_loop", "-1", "-i", os.Args[2]}
	}
	c, err := testcam.Open(os.Args[1], "libx264", "pcm_mulaw", input...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "play:", err)
		os.Exit(1)
	}
	fmt.Printf("%s, login %s and %s\n", c.URL, testcam.Username, testcam.Password)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	<-stop
	c.Stop()
}
