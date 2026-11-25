// Command plugin-shots captures a screenshot of each plugin's editor.
//
// It starts each plugin image with the host image mounted, connects to the
// host control/audio sockets, opens the editor, and saves a JPEG frame as
// web/static/image/plugin/<key>.jpg.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"vst-browser-demo/internal/engine"
	hostpb "vst-browser-demo/internal/hostpb"
	wire "vst-browser-demo/internal/proto"
)

const (
	hostFrameCommands byte = 2
	hostFrameEvent    byte = 3
)

type hostConn struct {
	control net.Conn
	audio   net.Conn
	writeMu sync.Mutex
}

func (c *hostConn) close() {
	if c.control != nil {
		c.control.Close()
	}
	if c.audio != nil {
		c.audio.Close()
	}
}

func (c *hostConn) send(commands ...*hostpb.ControlCommand) error {
	payload, err := proto.Marshal(&hostpb.CommandBatch{Commands: commands})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.control.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return wire.Write(c.control, hostFrameCommands, payload)
}

func dialSockets(dir string, timeout time.Duration) (*hostConn, error) {
	controlPath := filepath.Join(dir, "control.sock")
	audioPath := filepath.Join(dir, "audio.sock")
	deadline := time.Now().Add(timeout)

	var control net.Conn
	var audio net.Conn
	for time.Now().Before(deadline) {
		if control == nil {
			control, _ = net.Dial("unix", controlPath)
		}
		if audio == nil {
			audio, _ = net.Dial("unix", audioPath)
		}
		if control != nil && audio != nil {
			return &hostConn{control: control, audio: audio}, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	if control != nil {
		control.Close()
	}
	if audio != nil {
		audio.Close()
	}
	return nil, fmt.Errorf("cannot connect to host sockets in %s", dir)
}

func waitReady(control net.Conn, timeout time.Duration) error {
	if err := control.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	for {
		frame, err := wire.Read(control)
		if err != nil {
			return err
		}
		if frame.Type != hostFrameEvent {
			continue
		}
		var event hostpb.Event
		if err := proto.Unmarshal(frame.Payload, &event); err != nil {
			return err
		}
		switch payload := event.Event.(type) {
		case *hostpb.Event_Ready:
			return nil
		case *hostpb.Event_Error:
			return errors.New(payload.Error.Message)
		}
	}
}

func editorCommand(open bool) *hostpb.ControlCommand {
	return &hostpb.ControlCommand{
		Command: &hostpb.ControlCommand_Editor{
			Editor: &hostpb.EditorCommand{Open: open},
		},
	}
}

func pointerCommand(x, y int, button int32, kind hostpb.PointerKind) *hostpb.ControlCommand {
	return &hostpb.ControlCommand{
		Command: &hostpb.ControlCommand_Pointer{
			Pointer: &hostpb.PointerCommand{X: int32(x), Y: int32(y), Button: button, Kind: kind},
		},
	}
}

func repaintCommand() *hostpb.ControlCommand {
	return &hostpb.ControlCommand{
		Command: &hostpb.ControlCommand_Repaint{Repaint: &hostpb.Repaint{}},
	}
}

func quitCommand() *hostpb.ControlCommand {
	return &hostpb.ControlCommand{
		Command: &hostpb.ControlCommand_Quit{Quit: &hostpb.Quit{}},
	}
}

type dialogRun struct {
	start int
	end   int
}

func dialogRunsOverlap(left, right dialogRun) bool {
	start := left.start
	if right.start > start {
		start = right.start
	}
	end := left.end
	if right.end < end {
		end = right.end
	}
	if end < start {
		return false
	}
	width := left.end - left.start + 1
	if other := right.end - right.start + 1; other < width {
		width = other
	}
	return float64(end-start+1) >= 0.8*float64(width)
}

// dialogClose locates the neutral-gray body of the dialog u-he draws when a
// demo plugin opens and returns the center of its top-right close button. The
// body starts below the dark u-he header; the close button sits 36 pixels
// above the first body row, at the body's right edge.
func dialogClose(frame []byte) (int, int, bool) {
	image, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		return 0, 0, false
	}
	bounds := image.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width < 320 || height < 150 {
		return 0, 0, false
	}
	left, right := width*15/100, width*85/100
	top, bottom := height*10/100, height*82/100

	mask := make([]bool, width*height)
	for y := top; y < bottom; y++ {
		for x := left; x < right; x++ {
			red, green, blue, _ := image.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
			red8, green8, blue8 := int(red>>8), int(green>>8), int(blue>>8)
			maximum, minimum := red8, red8
			if green8 > maximum {
				maximum = green8
			}
			if blue8 > maximum {
				maximum = blue8
			}
			if green8 < minimum {
				minimum = green8
			}
			if blue8 < minimum {
				minimum = blue8
			}
			// The dialog body is a neutral vertical gradient. Plugin panels
			// also contain gray controls, but they do not form a long,
			// persistent horizontal band of this width.
			if maximum-minimum <= 5 && red8 >= 115 && red8 <= 240 {
				mask[y*width+x] = true
			}
		}
	}

	// Collect body-width runs on each row. A dialog can touch light-colored UI
	// panels, so its full connected component is unreliable; the body's own
	// ~380-pixel-wide bands remain distinct.
	rows := make([][]dialogRun, height)
	for y := top; y < bottom; y++ {
		for x := left; x < right; {
			if !mask[y*width+x] {
				x++
				continue
			}
			start := x
			for x < right && mask[y*width+x] {
				x++
			}
			if runWidth := x - start; runWidth >= 300 && runWidth <= 500 {
				rows[y] = append(rows[y], dialogRun{start: start, end: x - 1})
			}
		}
	}

	for y := top; y < bottom; y++ {
		for _, run := range rows[y] {
			center := (run.start + run.end) / 2
			if center < width*25/100 || center > width*75/100 {
				continue
			}
			score := 1
			for _, delta := range []int{15, 30, 60, 100, 140} {
				if y+delta >= height {
					break
				}
				for _, below := range rows[y+delta] {
					if dialogRunsOverlap(run, below) {
						score++
						break
					}
				}
			}
			if score < 4 {
				continue
			}
			closeY := y - 36
			if closeY < 0 {
				continue
			}
			return run.end - 23, closeY, true
		}
	}
	return 0, 0, false
}

// trimMargins removes uniform black or white borders left behind when a
// plugin asks the host to grow its window for a dialog. The edge color is
// sampled per row or column so a dark editor background is not confused with
// a black margin.
func trimMargins(frame []byte) []byte {
	decoded, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		return frame
	}
	bounds := decoded.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width < 64 || height < 64 {
		return frame
	}
	pixel := func(x, y int) (int, int, int) {
		red, green, blue, _ := decoded.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
		return int(red >> 8), int(green >> 8), int(blue >> 8)
	}
	neutralEdge := func(red, green, blue int) bool {
		dark := red < 32 && green < 32 && blue < 32
		light := red > 224 && green > 224 && blue > 224
		return dark || light
	}
	matches := func(x, y, red8, green8, blue8 int) bool {
		red, green, blue := pixel(x, y)
		return abs(red-red8) <= 10 && abs(green-green8) <= 10 && abs(blue-blue8) <= 10
	}
	rowEmpty := func(y int) bool {
		red8, green8, blue8 := pixel(0, y)
		if !neutralEdge(red8, green8, blue8) {
			return false
		}
		matched := 0
		for x := 0; x < width; x++ {
			if matches(x, y, red8, green8, blue8) {
				matched++
			}
		}
		return matched >= width*99/100
	}
	columnEmpty := func(x int) bool {
		red8, green8, blue8 := pixel(x, 0)
		if !neutralEdge(red8, green8, blue8) {
			return false
		}
		matched := 0
		for y := 0; y < height; y++ {
			if matches(x, y, red8, green8, blue8) {
				matched++
			}
		}
		return matched >= height*99/100
	}

	left, right := 0, width-1
	top, bottom := 0, height-1
	for top <= bottom && rowEmpty(top) {
		top++
	}
	for bottom >= top && rowEmpty(bottom) {
		bottom--
	}
	for left <= right && columnEmpty(left) {
		left++
	}
	for right >= left && columnEmpty(right) {
		right--
	}
	if left == 0 && top == 0 && right == width-1 && bottom == height-1 {
		return frame
	}
	if right-left+1 < width*2/5 || bottom-top+1 < height*2/5 {
		return frame
	}

	cropped := image.NewRGBA(image.Rect(0, 0, right-left+1, bottom-top+1))
	draw.Draw(cropped, cropped.Bounds(), decoded,
		image.Point{X: bounds.Min.X + left, Y: bounds.Min.Y + top}, draw.Src)
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, cropped, &jpeg.Options{Quality: 85}); err != nil {
		return frame
	}
	return encoded.Bytes()
}

func abs(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func capture(plugin engine.Plugin, target string, settle, loadTimeout time.Duration, dismiss bool, dismissX, dismissY int, readOnly bool) error {
	dir, err := os.MkdirTemp("", "vst-plugin-shot-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o777); err != nil {
		return err
	}

	name := fmt.Sprintf("vst-shot-%s-%d", strings.ReplaceAll(plugin.Key, "/", "-"), time.Now().UnixNano())
	args := []string{
		"run", "--rm", "--name", name,
		"-e", "DISPLAY=:99",
		"-v", dir + ":/run/vst:rw",
	}
	if readOnly {
		args = append(args,
			"--read-only",
			"--tmpfs", "/tmp:rw,size=256m",
			"--tmpfs", "/home/vst:rw,size=64m",
			"--tmpfs", "/root:rw,size=512m",
			"--tmpfs", "/run:rw,size=16m",
			"--tmpfs", "/var/lib/xkb:rw,size=16m",
		)
	}
	args = append(args,
		plugin.Image,
		"--sockets", "/run/vst",
		"--plugin", plugin.Path,
		"--format", plugin.Format,
	)
	if plugin.ID != "" {
		args = append(args, "--plugin-id", plugin.ID)
	}

	var logs bytes.Buffer
	command := exec.Command("podman", args...)
	command.Stdout = &logs
	command.Stderr = &logs
	if err := command.Start(); err != nil {
		return err
	}
	defer func() {
		_ = exec.Command("podman", "kill", name).Run()
		_ = command.Wait()
	}()

	connection, err := dialSockets(dir, 30*time.Second)
	if err != nil {
		return err
	}
	defer connection.close()

	if err := waitReady(connection.control, loadTimeout); err != nil {
		return fmt.Errorf("host did not become ready: %w", err)
	}
	if err := connection.send(editorCommand(true)); err != nil {
		return fmt.Errorf("open editor: %w", err)
	}

	start := time.Now()
	timers := []*time.Timer{
		time.AfterFunc(settle, func() { _ = connection.send(repaintCommand()) }),
		time.AfterFunc(settle+2*time.Second, func() { _ = connection.send(repaintCommand()) }),
	}
	dialogDismissed := false
	defer func() {
		for _, timer := range timers {
			timer.Stop()
		}
	}()

	captureDeadline := start.Add(settle + 4*time.Second)
	var last []byte
	for {
		if time.Now().After(captureDeadline) && len(last) > 0 {
			last = trimMargins(last)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			temporary := target + ".tmp"
			if err := os.WriteFile(temporary, last, 0o644); err != nil {
				return err
			}
			if err := os.Rename(temporary, target); err != nil {
				return err
			}
			_ = connection.send(quitCommand())
			return nil
		}
		if time.Now().After(captureDeadline) {
			return errors.New("timed out waiting for an editor frame")
		}

		_ = connection.control.SetReadDeadline(time.Now().Add(1 * time.Second))
		frame, err := wire.Read(connection.control)
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				continue
			}
			return fmt.Errorf("read editor frame: %w", err)
		}
		if frame.Type != hostFrameEvent {
			continue
		}
		var event hostpb.Event
		if err := proto.Unmarshal(frame.Payload, &event); err != nil {
			continue
		}
		switch payload := event.Event.(type) {
		case *hostpb.Event_Video:
			last = append(last[:0], payload.Video.Jpeg...)
		case *hostpb.Event_Error:
			return errors.New(payload.Error.Message)
		case *hostpb.Event_Editor:
			if !payload.Editor.Open {
				return errors.New("plugin editor closed")
			}
		}

		if dismiss && !dialogDismissed && len(last) > 0 && time.Since(start) >= time.Second {
			// u-he's unregistered dialog is centered and only closes via its X
			// button. Its position and size differ between plugins, so locate
			// the large neutral-gray dialog body in the captured frame instead
			// of assuming a fixed offset.
			x, y, found := dialogClose(last)
			if found {
				if dismissX >= 0 {
					x = dismissX
				}
				if dismissY >= 0 {
					y = dismissY
				}
				_ = connection.send(pointerCommand(x, y, 0, hostpb.PointerKind_POINTER_MOVE))
				time.Sleep(100 * time.Millisecond)
				_ = connection.send(pointerCommand(x, y, 0, hostpb.PointerKind_POINTER_DOWN))
				time.Sleep(100 * time.Millisecond)
				_ = connection.send(pointerCommand(x, y, 0, hostpb.PointerKind_POINTER_UP))
				dialogDismissed = true
			}
		}
	}
}

func main() {
	out := flag.String("out", "web/static/image/plugin", "output image directory")
	only := flag.String("only", "", "comma-separated plugin keys")
	force := flag.Bool("force", false, "overwrite existing images")
	settle := flag.Duration("settle", 2*time.Second, "editor render delay before the first repaint")
	timeout := flag.Duration("timeout", 3*time.Minute, "maximum plugin startup time")
	dismiss := flag.Bool("dismiss", false, "click the centered first-run demo dialog closed (u-he)")
	dismissX := flag.Int("dismiss-x", -1, "override the dismiss click X coordinate")
	dismissY := flag.Int("dismiss-y", -1, "override the dismiss click Y coordinate")
	readOnly := flag.Bool("read-only", false, "run containers with the engine's read-only root and tmpfs mounts")
	flag.Parse()

	allowed := map[string]bool{}
	if *only != "" {
		for _, key := range strings.Split(*only, ",") {
			allowed[strings.TrimSpace(key)] = true
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	plugins, err := engine.LoadLabelCatalog(ctx)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}

	captured := 0
	skipped := 0
	failed := 0
	for _, plugin := range plugins {
		if len(allowed) > 0 && !allowed[plugin.Key] {
			continue
		}
		target := filepath.Join(*out, plugin.Key+".jpg")
		if !*force {
			if _, err := os.Stat(target); err == nil {
				skipped++
				continue
			}
		}

		delay := *settle
		if plugin.Runtime == "wine" && delay < 3*time.Second {
			delay = 3 * time.Second
		}
		loadTimeout := *timeout
		if plugin.Startup+30*time.Second > loadTimeout {
			loadTimeout = plugin.Startup + 30*time.Second
		}

		fmt.Printf("capturing %s (%s)...\n", plugin.Key, plugin.Name)
		// The centered dismissal click is u-he's first-run dialog. Do not send
		// it to other vendors' demos, where it could change a control.
		dismissDialog := *dismiss && plugin.Demo && plugin.Developer == "u-he"
		if err := capture(plugin, target, delay, loadTimeout, dismissDialog, *dismissX, *dismissY, *readOnly); err != nil {
			fmt.Fprintf(os.Stderr, "failed %s: %v\n", plugin.Key, err)
			failed++
			continue
		}
		captured++
	}

	fmt.Printf("captured: %d, existing: %d, failed: %d\n", captured, skipped, failed)
	if failed > 0 {
		os.Exit(1)
	}
}
