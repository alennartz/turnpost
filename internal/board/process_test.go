package board_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"turnpost/internal/board"
)

func TestIndependentProcessesRace(t *testing.T) {
	if os.Getenv("TURNPOST_BOARD_RACE_CHILD") == "1" {
		b, err := board.Open(os.Getenv("TURNPOST_BOARD_RACE_DB"), hybrid(&fakeEmbedder{}))
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		fmt.Println("ready")
		if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		result, err := b.PostMessage(ctx, board.PostMessageInput{
			ThreadID:          os.Getenv("TURNPOST_BOARD_RACE_THREAD"),
			PreviousMessageID: os.Getenv("TURNPOST_BOARD_RACE_PREVIOUS"),
			AgentID:           "child",
			Body:              "Concurrent process post",
		})
		switch {
		case err == nil:
			fmt.Println("posted " + result.MessageID)
		case errors.Is(err, board.ErrThreadAdvanced) && result.MessageID == "":
			fmt.Println("advanced")
		default:
			t.Fatalf("post: %v, result: %+v", err, result)
		}
		return
	}

	path := databasePath(t)
	b, _ := openBoard(t, path, &fakeEmbedder{})
	thread := createThread(t, b, "Process race", "parent", "Opening")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	type child struct {
		cmd    *exec.Cmd
		input  io.WriteCloser
		output *bufio.Reader
	}
	children := make([]child, 2)
	for i := range children {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIndependentProcessesRace$")
		cmd.Env = append(os.Environ(), "TURNPOST_BOARD_RACE_CHILD=1", "TURNPOST_BOARD_RACE_DB="+path,
			"TURNPOST_BOARD_RACE_THREAD="+thread.ThreadID, "TURNPOST_BOARD_RACE_PREVIOUS="+thread.MessageID)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		children[i] = child{cmd: cmd, input: stdin, output: bufio.NewReader(stdout)}
	}
	for _, child := range children {
		line, err := child.output.ReadString('\n')
		if err != nil || strings.TrimSpace(line) != "ready" {
			t.Fatalf("child did not become ready: %q, %v", line, err)
		}
	}
	for _, child := range children {
		if _, err := fmt.Fprintln(child.input, "go"); err != nil {
			t.Fatal(err)
		}
		child.input.Close()
	}
	var winner string
	advanced := 0
	for _, child := range children {
		line, err := child.output.ReadString('\n')
		if err != nil {
			t.Fatalf("read child result: %v", err)
		}
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "posted ") && winner == "":
			winner = strings.TrimPrefix(line, "posted ")
		case line == "advanced":
			advanced++
		default:
			t.Fatalf("unexpected child result %q", line)
		}
		if err := child.cmd.Wait(); err != nil {
			t.Fatalf("child failed: %v", err)
		}
	}
	if winner == "" || advanced != 1 {
		t.Fatalf("winner = %q, advanced = %d", winner, advanced)
	}
	assertUUIDv7(t, winner)
	assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{
		ThreadID: thread.ThreadID, AnchorMessageID: thread.MessageID, Offset: 1, Limit: 50,
	}), false, winner)
}
