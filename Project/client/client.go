/*
 * client.go
 *
 * Author:     Harshvardhan Kaul; Nguyen Do
 * Course:     CS 372
 * Assignment: Project - Part 3, Creative Program
 * Instructor: Dr.Mcann
 * TAs:        -
 * Due date:   December 6, 2026
 *
 * PROBLEM DESCRIPTION
 *   The client half of the chat application:It connects to the chat server, shows everything the
 *   server sends, and sends every line the user types.
 *
 * TECHNIQUES USED
 *   - Two goroutines: one listens to the server and prints what arrives
 *    ; the main goroutine reads the keyboard.
 *   - A mutex keeps the two from printing over each other.
 *   - The server's control strings are honoured exactly as in the client:
 *       r--ShutDown--r  close the connection and exit
 *       r--Clear--r     clear the screen
 *       r--EmpList--r   forget saved lines (nothing to do here; see below)
 *       r-m-r...        a chat message: shown without the 5-character marker
 *       anything else   shown with the prefix "[SERVER] "
 *   - Colours use ANSI escape codes (bright green text, as in the theme).
 *
 * OPERATIONAL REQUIREMENTS
 *   Language: Go ; standard library only.
 *   Run:      go run ./client                       (connects to localhost:3000)
 *             go run ./client -addr 192.168.1.20:3000
 *   Input:    typed at the keyboard. Type "quit" to leave.
 *
 * FEATURES NOT INCLUDED / KNOWN LIMITATIONS
 *   - While you are typing, a message arriving from the server is printed on
 *     its own line and your prompt is redrawn; text you had already typed
 *     is still in the terminal's input buffer but is no longer visible.
 *   - There is no encryption (the server has none either).
 */
package main

import (
	"bufio"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
)

const (
	shutdownMarker  = "r--ShutDown--r" // server asks the client to close
	clearMarker     = "r--Clear--r"    // server asks the client to clear the screen
	emptyListMarker = "r--EmpList--r"  // server asks the client to forget saved lines
	messagePrefix   = "r-m-r"          // marks a chat message
	greenText       = "\033[92m"       // ANSI: bright green foreground
	resetText       = "\033[0m"        // ANSI: default colours
	clearScreenCode = "\033[2J\033[H"  // ANSI: clear screen, cursor to top-left
	eraseLineCode   = "\r\033[K"       // ANSI: cursor to line start, erase the line
	promptText      = "[You] > "       // shown while waiting for the user to type
)

// screen serialises printing so the listener and keyboard goroutines never interleave.
type screen struct {
	mutex sync.Mutex // held while anything is printed
}

/*
 * Method: showServerLine
 *
 * Purpose: Prints one line from the server, then redraws the prompt.
 *   The control strings are handled here
 *
 * Pre-condition:  none.
 * Post-condition: the line was displayed or its control action was done.
 * Returns: true if the client should exit (the server asked it to close).
 *
 * Parameters:
 *   display - (in/out) the screen (method receiver)
 *   line    - (in) one line received from the server
 */
func (display *screen) showServerLine(line string) bool {
	display.mutex.Lock()
	defer display.mutex.Unlock()

	switch {
	case line == shutdownMarker:
		fmt.Print(eraseLineCode + "Connection closed by the server.\n" + resetText)
		return true
	case line == clearMarker:
		fmt.Print(clearScreenCode + greenText)

	case strings.HasPrefix(line, messagePrefix):
		fmt.Print(eraseLineCode + strings.TrimPrefix(line, messagePrefix) + "\n")
	default:
		fmt.Print(eraseLineCode + "[SERVER] " + line + "\n")
	}
	fmt.Print(promptText)
	return false
}

/*
 * Function: listenToServer
 *
 * Purpose: The listener goroutine . It prints every
 *   line the server sends, and ends the program when the connection closes.
 *
 * Pre-condition:  started with "go listenToServer(...)".
 * Post-condition: the process has exited.
 * Returns: nothing.
 *
 * Parameters:
 *   connection - (in) the connection to the server
 *   display    - (in/out) the screen to print on
 */
func listenToServer(connection net.Conn, display *screen) {
	scanner := bufio.NewScanner(connection) // reads the server's lines
	scanner.Buffer(make([]byte, 0, 4096), 65536)

	for scanner.Scan() {
		if display.showServerLine(scanner.Text()) {
			connection.Close()
			os.Exit(0)
		}
	}

	display.mutex.Lock()
	fmt.Print(eraseLineCode + "Connection to server closed.\n" + resetText)
	os.Exit(0)
}

/*
 * Function: main
 *
 * Purpose: Connects to the server, starts the listener goroutine, and sends
 *   every non-empty line the user types. "quit" closes the connection.
 *
 * Pre-condition:  none.
 * Post-condition: the connection is closed (exits with status 1 if the
 *                 server cannot be reached).
 * Returns: nothing.
 *
 * Parameters: none (options come from the command line).
 */
func main() {
	address := flag.String("addr", "localhost:3000", "address of the chat server") // server to connect to
	flag.Parse()

	connection, dialError := net.Dial("tcp", *address) // the connection to the server
	if dialError != nil {
		fmt.Println("Error Server Connection:", dialError)
		os.Exit(1)
	}
	defer connection.Close()

	display := &screen{} // shared by both goroutines
	fmt.Print(greenText)
	display.mutex.Lock()
	fmt.Print("[SERVER] Type your message below (type 'quit' to exit):\n" + promptText)
	display.mutex.Unlock()

	go listenToServer(connection, display)

	keyboard := bufio.NewScanner(os.Stdin) // what the user types
	for keyboard.Scan() {
		message := strings.TrimSpace(keyboard.Text()) // the line without surrounding spaces
		if strings.ToLower(message) == "quit" {
			break
		}

		if message != "" {
			if _, writeError := fmt.Fprintln(connection, message); writeError != nil {
				display.mutex.Lock()
				fmt.Print(eraseLineCode + "[You] > ERROR MESSAGE COULD NOT BE SENT\n" + promptText)
				display.mutex.Unlock()
			}
		}
		display.mutex.Lock()
		fmt.Print(promptText)
		display.mutex.Unlock()
	}
	fmt.Print(resetText + "\n")
}
