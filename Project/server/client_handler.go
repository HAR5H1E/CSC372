/*
 * client_handler.go
 *
 * Type:         ClientHandler
 * Author:       Harshvardhan Kaul; Nguyen Do
 * Package:      main (the server program)
 * Depends on:   bufio, crypto/rand, encoding/hex, errors, fmt, io, log, net,
 *               os, strings, sync, time (standard library);
 *               golang.org/x/crypto/bcrypt; DBManager
 * Inheritance:  none.
 *
 * Purpose: One ClientHandler serves one connected user, in its own
 *   goroutine . It runs the LOGIN OR REGISTER dialogue,
 *	 then the main command loop (@user messages,
 *   /add, /contacts, /details, /history, /clear, /delete, help).
 *
 *   Protocol:
 *	 here each
 *   string is sent as a line of text ending in "\n"). The control strings
 *   "r--ShutDown--r", "r--Clear--r" and "r--EmpList--r", and the prefix
 *   "r-m-r" that marks a chat message, are unchanged.
 *
 *   Concurrency: other handlers call sendMessage on this handler to deliver
 *   direct messages, while this handler's own goroutine is also writing, so
 *   every write goes through write(), which holds a mutex.
 *
 * Public constants: none (package-private protocol constants are below).
 * Public variables: none.
 * Constructors:     newClientHandler(...)
 * Methods:          run, closeConnection, write, writeAll, ask, readLine,
 *                   sendMessage, userLogin, registerFlow, loginFlow,
 *                   mainPage, slashCommand, senderCommand,
 *                   getDetailsCommand, deleteUserCommand, addUserCommand,
 *                   getContactsCommand, getMessages, getCommands,
 *                   clearCommand; helpers newUUID, timeStamp and
 *                   sessionRegistry (add, set, get, remove).
 */
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	maxLineBytes       = 4096               // longest line accepted from a client
	maxLoginAttempts   = 5                  // wrong logins allowed before the connection is closed
	maxPasswordBytes   = 72                 // bcrypt only uses the first 72 bytes of a password
	writeTimeout       = 10 * time.Second   // longest a single socket write may take
	defaultIdleTimeout = 15 * time.Minute   // idle time before a user is dropped
	timestampLayout    = "2006-01-02 15:04" // Go's way of writing the Date pattern "yyyy-MM-dd HH:mm"
	shutdownMarker     = "r--ShutDown--r"   // tells the client to close its connection
	clearMarker        = "r--Clear--r"      // tells the client to clear its chat feed
	emptyListMarker    = "r--EmpList--r"    // tells the client to forget its saved feed lines
	messagePrefix      = "r-m-r"            // marks a line as a chat message for the client
)

// loginOutcome says how the login dialogue ended.
type loginOutcome int

const (
	loginSucceeded loginOutcome = iota // the user is authenticated
	loginWentBack                      // the user typed "back"
	loginLockedOut                     // too many wrong attempts
)

// sessionRegistry is the set of logged-in users
// . A mutex makes it safe for many goroutines.
type sessionRegistry struct {
	mutex    sync.Mutex                // protects the map
	handlers map[string]*ClientHandler // username -> that user's handler
}

// newSessionRegistry creates an empty registry.
func newSessionRegistry() *sessionRegistry {
	return &sessionRegistry{handlers: make(map[string]*ClientHandler)}
}

/*
 * Method: add (sessionRegistry)
 *
 * Purpose: Records a login only if nobody is logged in under that name. The
 *   check and the insert happen under one lock, so two simultaneous logins
 *   for one account cannot both succeed.
 *
 * Pre-condition:  none.
 * Post-condition: on success the handler is registered under the name.
 * Returns: true if registered, false if the name already has a session.
 *
 * Parameters:
 *   registry - (in/out) the registry (method receiver)
 *   name     - (in) the username
 *   handler  - (in) the user's handler
 */
func (registry *sessionRegistry) add(name string, handler *ClientHandler) bool {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if _, exists := registry.handlers[name]; exists {
		return false
	}
	registry.handlers[name] = handler
	return true
}

/*
 * Method: set (sessionRegistry)
 *
 * Purpose: Records a login, replacing any older entry
 *
 * Pre-condition:  none.
 * Post-condition: the handler is registered under the name.
 * Returns: nothing.
 *
 * Parameters:
 *   registry - (in/out) the registry (method receiver)
 *   name     - (in) the username
 *   handler  - (in) the user's handler
 */
func (registry *sessionRegistry) set(name string, handler *ClientHandler) {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	registry.handlers[name] = handler
}

/*
 * Method: get (sessionRegistry)
 *
 * Purpose: Finds the handler of a logged-in user.
 *
 * Pre-condition:  none.
 * Post-condition: the registry is not changed.
 * Returns: the handler, or nil if that user is not logged in.
 *
 * Parameters:
 *   registry - (in) the registry (method receiver)
 *   name     - (in) the username
 */
func (registry *sessionRegistry) get(name string) *ClientHandler {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	return registry.handlers[name]
}

/*
 * Method: remove (sessionRegistry)
 *
 * Purpose: Removes a login, but only if the entry still belongs to the given
 *   handler, so one connection can never remove another connection's session.
 *
 * Pre-condition:  none.
 * Post-condition: the handler is no longer registered under the name.
 * Returns: nothing.
 *
 * Parameters:
 *   registry - (in/out) the registry (method receiver)
 *   name     - (in) the username
 *   handler  - (in) the handler that is leaving
 */
func (registry *sessionRegistry) remove(name string, handler *ClientHandler) {
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	if registry.handlers[name] == handler {
		delete(registry.handlers, name)
	}
}

// ClientHandler serves one connected user; see the block comment at the top of the file.
type ClientHandler struct {
	connection   net.Conn         // the user's TCP socket
	scanner      *bufio.Scanner   // reads the socket one line at a time (this goroutine only)
	writeMutex   sync.Mutex       // serialises writes from this and other goroutines
	userID       string           // username once logged in ("" before that)
	database     *DBManager       // shared database access
	sessions     *sessionRegistry // shared table of logged-in users
	idleTimeout  time.Duration    // how long a read may wait before the user is dropped
	passwordCost int              // bcrypt work factor used when hashing new passwords
}

/*
 * Function: newClientHandler
 *
 * Purpose: Constructor. Wraps an accepted connection. It starts no goroutine;
 *   the server starts "go handler.run()".
 *
 * Pre-condition:  connection is open.
 * Post-condition: the handler is ready to run.
 * Returns: a pointer to the new ClientHandler.
 *
 * Parameters:
 *   connection  - (in) the accepted connection
 *   database    - (in) the shared database manager
 *   sessions    - (in/out) the shared registry of logged-in users
 *   idleTimeout - (in) idle time allowed before disconnecting the user
 *   passwordCost - (in) bcrypt work factor for hashing new passwords
 */
func newClientHandler(connection net.Conn, database *DBManager, sessions *sessionRegistry,
	idleTimeout time.Duration, passwordCost int) *ClientHandler {

	scanner := bufio.NewScanner(connection) // splits the stream into lines
	scanner.Buffer(make([]byte, 0, 512), maxLineBytes)

	return &ClientHandler{
		connection:   connection,
		scanner:      scanner,
		database:     database,
		sessions:     sessions,
		idleTimeout:  idleTimeout,
		passwordCost: passwordCost,
	}
}

/*
 * Function: timeStamp
 *
 * Purpose: Returns the current local time as "yyyy-MM-dd HH:mm".
 *
 * Pre-condition:  none.
 * Post-condition: none.
 * Returns: the formatted time.
 */
func timeStamp() string {
	return time.Now().Format(timestampLayout)
}

/*
 * Function: newUUID
 *
 * Purpose: Makes a random version-4 UUID and removes the dashes. It uses the
 *   operating system's secure random source.
 *
 * Pre-condition:  none.
 * Post-condition: none.
 * Returns: 32 hexadecimal characters.
 */
func newUUID() string {
	var raw [16]byte // 128 random bits
	if _, readError := rand.Read(raw[:]); readError != nil {
		panic(readError) // the system random source failing is not recoverable
	}
	raw[6] = (raw[6] & 0x0f) | 0x40 // version 4
	raw[8] = (raw[8] & 0x3f) | 0x80 // RFC 4122 variant
	return hex.EncodeToString(raw[:])
}

/*
 * Method: run
 *
 * Purpose: The handler's goroutine. Runs the login dialogue and then the
 *   main page, and cleans up when either ends for any reason (user left,
 *   idle timeout, network error, or too many wrong passwords).
 *
 * Pre-condition:  started with "go handler.run()".
 * Post-condition: the user is removed from the registry and the socket is closed.
 * Returns: nothing.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 */
func (handler *ClientHandler) run() {
	defer handler.closeConnection()

	authenticated, runError := handler.userLogin() // true once the user is logged in
	if runError == nil && authenticated {
		runError = handler.mainPage()
	}

	remoteHost := handler.connection.RemoteAddr().String() // for the log lines
	switch {
	case errors.Is(runError, os.ErrDeadlineExceeded):
		log.Println(remoteHost, "Has TimedOut")
		handler.write("You have TimedOut")
	case runError != nil:
		log.Println(remoteHost, "Has Left the server")
	}
}

/*
 * Method: closeConnection
 *
 * Purpose: Removes the user from the registry and closes the socket.
 *   Closing the socket also ends any blocked read.
 *
 * Pre-condition:  none.
 * Post-condition: the connection is closed.
 * Returns: nothing.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 */
func (handler *ClientHandler) closeConnection() {
	if handler.userID != "" {
		handler.sessions.remove(handler.userID, handler)
		log.Println("Removed User:", handler.userID)
	}
	handler.connection.Close()
}

/*
 * Method: write
 *
 * Purpose: Sends one line to the user. Safe to call from any goroutine.
 *
 * Pre-condition:  none.
 * Post-condition: the line was written, or an error is returned.
 * Returns: nil on success, otherwise the network error.
 *
 * Parameters:
 *   handler - (in) the handler (method receiver)
 *   text    - (in) the line, without a newline
 */
func (handler *ClientHandler) write(text string) error {
	handler.writeMutex.Lock()
	defer handler.writeMutex.Unlock()

	handler.connection.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, writeError := io.WriteString(handler.connection, text+"\n")
	return writeError
}

/*
 * Method: writeAll
 *
 * Purpose: Sends several lines in order, stopping at the first failure.
 *
 * Pre-condition:  none.
 * Post-condition: all lines were written, or an error is returned.
 * Returns: nil on success, otherwise the first network error.
 *
 * Parameters:
 *   handler - (in) the handler (method receiver)
 *   lines   - (in) the lines to send
 */
func (handler *ClientHandler) writeAll(lines ...string) error {
	for _, line := range lines { // each line in turn
		if writeError := handler.write(line); writeError != nil {
			return writeError
		}
	}
	return nil
}

/*
 * Method: readLine
 *
 * Purpose: Waits for the next line from the user, giving up after the idle
 *   timeout .
 *
 * Pre-condition:  only called from this handler's own goroutine.
 * Post-condition: one line was consumed.
 * Returns: the line without its newline; or an error: io.EOF if the user
 *          disconnected, or an error matching os.ErrDeadlineExceeded if the
 *          user was idle for too long.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 */
func (handler *ClientHandler) readLine() (string, error) {
	handler.connection.SetReadDeadline(time.Now().Add(handler.idleTimeout))
	if handler.scanner.Scan() {
		return handler.scanner.Text(), nil
	}
	if scanError := handler.scanner.Err(); scanError != nil {
		return "", scanError
	}
	return "", io.EOF
}

/*
 * Method: ask
 *
 * Purpose: Sends a prompt and returns the user's answer.
 *
 * Pre-condition:  none.
 * Post-condition: one line was sent and one consumed.
 * Returns: the answer, or the first error.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 *   prompt  - (in) the prompt line, such as "ENTER UserName"
 */
func (handler *ClientHandler) ask(prompt string) (string, error) {
	if writeError := handler.write(prompt); writeError != nil {
		return "", writeError
	}
	return handler.readLine()
}

/*
 * Method: sendMessage
 *
 * Purpose: Delivers a direct message to THIS user from another user. It is
 *   called by the sender's goroutine. If delivery fails, the sender is told.
 *
 * Pre-condition:  sender is logged in.
 * Post-condition: the message was written, or the sender was told it failed.
 * Returns: nothing.
 *
 * Parameters:
 *   handler - (in) the recipient's handler (method receiver)
 *   sender  - (in) the sender's handler
 *   message - (in) the text
 */
func (handler *ClientHandler) sendMessage(sender *ClientHandler, message string) {
	line := messagePrefix + "[" + timeStamp() + "] " + sender.userID + " : " + message // formatted chat line
	if writeError := handler.write(line); writeError != nil {
		sender.write("ERROR SENDING MESSAGE")
	}
}

/*
 * Method: userLogin
 *
 * Purpose: Runs the "LOGIN OR REGISTER" dialogue until the user is logged
 *   in, is locked out, or disconnects.
 *
 * Pre-condition:  none.
 * Post-condition: if true is returned, handler.userID is set and registered.
 * Returns: (true, nil) if logged in; (false, nil) if locked out;
 *          (false, error) if the connection failed or timed out.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 */
func (handler *ClientHandler) userLogin() (bool, error) {
	for {
		choice, askError := handler.ask("LOGIN OR REGISTER") // what the user typed
		if askError != nil {
			return false, askError
		}
		lowered := strings.ToLower(choice) // case-insensitive comparison

		switch {
		case strings.HasPrefix(lowered, "register"):
			registered, flowError := handler.registerFlow() // true if an account was created
			if flowError != nil {
				return false, flowError
			}
			if registered {
				return true, nil
			}
		case strings.HasPrefix(lowered, "login"):
			outcome, flowError := handler.loginFlow() // how the login dialogue ended
			if flowError != nil {
				return false, flowError
			}
			if outcome == loginSucceeded {
				return true, nil
			}
			if outcome == loginLockedOut {
				return false, nil
			}
		default:
			if writeError := handler.write("Invalid Either Login or Register"); writeError != nil {
				return false, writeError
			}
		}
	}
}

/*
 * Method: registerFlow
 *
 * Purpose: The register dialogue: choose a free username and a password,
 *   store the account (password hashed with bcrypt) and show the user their
 *   UUID. Typing "back" at either prompt returns to the main menu.
 *
 * Pre-condition:  none.
 * Post-condition: if true is returned, the account exists and the user is logged in.
 * Returns: (true, nil) if registered; (false, nil) if the user went back or
 *          registration failed; (false, error) on a connection error.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 */
func (handler *ClientHandler) registerFlow() (bool, error) {
	username, askError := handler.ask("ENTER UserName") // the name the user wants
	if askError != nil {
		return false, askError
	}
	for strings.ToLower(username) != "back" && !handler.usernameAvailable(username) {
		var err error // error from the retry prompt
		if err = handler.write("UserNames Unavailable"); err != nil {
			return false, err
		}
		if username, err = handler.ask("ENTER UserName"); err != nil {
			return false, err
		}
	}
	if strings.ToLower(username) == "back" {
		return false, nil
	}

	password, askError := handler.ask("ENTER Password") // the password the user wants
	if askError != nil {
		return false, askError
	}
	for strings.ToLower(password) != "back" &&
		(password == "" || strings.ToLower(password) == "null" || len(password) > maxPasswordBytes) {
		complaint := "Cannot Enter Password as Null" // reason shown to the user
		if len(password) > maxPasswordBytes {
			complaint = fmt.Sprintf("Password too long (%d characters at most)", maxPasswordBytes)
		}
		var err error // error from the retry prompt
		if err = handler.write(complaint); err != nil {
			return false, err
		}
		if password, err = handler.ask("ENTER Password"); err != nil {
			return false, err
		}
	}
	if strings.ToLower(password) == "back" {
		return false, nil
	}

	passwordHash, hashError := bcrypt.GenerateFromPassword([]byte(password), handler.passwordCost) // salted hash to store
	if hashError != nil {
		return false, handler.write("Registration failed")
	}
	uuid := newUUID() // secret others need in order to add this user as a contact

	if insertError := handler.database.insertRow(username, string(passwordHash), uuid); insertError != nil {
		log.Println("registration failed:", insertError)
		return false, handler.write("Registration failed")
	}

	handler.userID = username
	handler.sessions.set(username, handler)
	return true, handler.writeAll("REGISTERED!", "YOUR UUID IS: "+uuid)
}

/*
 * Method: usernameAvailable
 *
 * Purpose: Checks that a username may be registered: non-empty, no spaces
 *   (they would break "@username message"), not the word "null", and not
 *   already taken.
 *
 * Pre-condition:  none.
 * Post-condition: nothing is changed.
 * Returns: true if the name can be used.
 *
 * Parameters:
 *   handler  - (in) the handler (method receiver)
 *   username - (in) the proposed name
 */
func (handler *ClientHandler) usernameAvailable(username string) bool {
	if username == "" || strings.ToLower(username) == "null" || strings.ContainsAny(username, " \t") {
		return false
	}
	return !handler.database.userExists(username)
}

/*
 * Method: loginFlow
 *
 * Purpose: The login dialogue. The user gets maxLoginAttempts tries to give
 *   a correct username and password for an account that is not already
 *   logged in elsewhere. Typing "back" returns to the main menu.
 *
 * Pre-condition:  none.
 * Post-condition: on loginSucceeded, handler.userID is set and registered.
 * Returns: how the dialogue ended, and an error if the connection failed.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 */
func (handler *ClientHandler) loginFlow() (loginOutcome, error) {
	for attempts := 0; attempts < maxLoginAttempts; { // wrong tries used so far
		username, askError := handler.ask("ENTER UserName") // typed username
		if askError != nil {
			return loginLockedOut, askError
		}
		if strings.ToLower(username) == "back" {
			return loginWentBack, nil
		}

		password, askError := handler.ask("ENTER Password") // typed password
		if askError != nil {
			return loginLockedOut, askError
		}
		if strings.ToLower(password) == "back" {
			return loginWentBack, nil
		}

		storedHash, found := handler.database.search(username) // bcrypt hash from the database
		if found && bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(password)) == nil &&
			handler.sessions.add(username, handler) {
			handler.userID = username
			return loginSucceeded, nil
		}

		attempts++
		if attempts < maxLoginAttempts {
			if writeError := handler.writeAll("Incorrect credentials or User session Exists.",
				fmt.Sprintf(" Try again (%d attempts left)", maxLoginAttempts-attempts)); writeError != nil {
				return loginLockedOut, writeError
			}
		}
	}
	return loginLockedOut, handler.write("Too Many Tries Exiting Program")
}

/*
 * Method: mainPage
 *
 * Purpose: The logged-in command loop. Reads one line at a time and runs it
 *   as a direct message ("@user text"), a slash command, or help. It only
 *   returns when the connection ends.
 *
 * Pre-condition:  the user is logged in.
 * Post-condition: none (returns only on error).
 * Returns: the error that ended the session (never nil).
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 */
func (handler *ClientHandler) mainPage() error {
	if writeError := handler.writeAll(emptyListMarker, clearMarker, "WELCOME TO THE MAIN PAGE",
		"(press help for commands or quit to exit)"); writeError != nil {
		return writeError
	}

	history, historyError := handler.database.searchHistory(handler.userID) // messages stored while the user was away
	if historyError != nil {
		log.Println("could not read history:", historyError)
	}
	if len(history) > 0 {
		if writeError := handler.write(fmt.Sprintf("You Have %d Messages", len(history))); writeError != nil {
			return writeError
		}
	}

	for {
		line, readError := handler.readLine() // the next thing the user typed
		if readError != nil {
			return readError
		}
		choice := strings.TrimSpace(line) // the line without surrounding spaces

		var commandError error // set if a write to the user failed
		switch {
		case strings.HasPrefix(choice, "@"):
			commandError = handler.senderCommand(choice)
		case strings.HasPrefix(choice, "/"):
			commandError = handler.slashCommand(choice, &history)
		case strings.HasPrefix(strings.ToLower(choice), "help"):
			commandError = handler.getCommands()
		default:
			commandError = handler.write("Incorrect format")
		}
		if commandError != nil {
			return commandError
		}
	}
}

/*
 * Method: slashCommand
 *
 * Purpose: Runs one "/command" line.
 *
 * Pre-condition:  choice starts with "/".
 * Post-condition: the command ran, or the user was told it is unknown.
 * Returns: a network error if writing to the user failed, else nil.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 *   choice  - (in) the whole trimmed line
 *   history - (in/out) the stored messages not yet shown to the user
 */
func (handler *ClientHandler) slashCommand(choice string, history *[]historyRow) error {
	command := strings.ToLower(strings.TrimPrefix(strings.SplitN(choice, " ", 2)[0], "/")) // e.g. "add"

	switch command {
	case "details":
		return handler.getDetailsCommand()
	case "delete":
		return handler.deleteUserCommand()
	case "add":
		return handler.addUserCommand()
	case "contacts":
		return handler.getContactsCommand()
	case "history":
		return handler.getMessages(history)
	case "clear":
		return handler.clearCommand()
	}
	return handler.write("Incorrect format")
}

/*
 * Method: senderCommand
 *
 * Purpose: "@username message": sends a direct message to a contact. If the
 *   contact is online it is delivered at once, otherwise it is stored in the
 *   database until they ask for their history.
 *
 * Pre-condition:  choice starts with "@".
 * Post-condition: the message was delivered or stored, or the user was told why not.
 * Returns: a network error if writing to the user failed, else nil.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 *   choice  - (in) the whole trimmed line
 */
func (handler *ClientHandler) senderCommand(choice string) error {
	parts := strings.SplitN(choice, " ", 2) // ["@username", "message"]
	if len(parts) != 2 {
		return handler.write("USAGE: @username message")
	}

	recipient := strings.TrimPrefix(parts[0], "@") // username of the intended reader
	if !handler.database.isContact(handler.userID, recipient) {
		return handler.write("RECIPIENT NOT IN YOUR CONTACTS LIST(Use cmd /add)")
	}

	if recipientHandler := handler.sessions.get(recipient); recipientHandler != nil {
		recipientHandler.sendMessage(handler, parts[1])
		return nil
	}

	if writeError := handler.write("RECIPIENT OFFLINE : Saving Messages"); writeError != nil {
		return writeError
	}
	if storeError := handler.database.insertChatRow(handler.userID, recipient, parts[1], timeStamp()); storeError != nil {
		log.Println("could not store message:", storeError)
		return handler.write("ERROR SENDING MESSAGE")
	}
	return nil
}

/*
 * Method: getDetailsCommand
 *
 * Purpose: "/details": shows the user's own name and UUID.
 *
 * Pre-condition:  the user is logged in.
 * Post-condition: the details were sent.
 * Returns: a network error if writing failed, else nil.
 *
 * Parameters:
 *   handler - (in) the handler (method receiver)
 */
func (handler *ClientHandler) getDetailsCommand() error {
	name, uuid, found := handler.database.getInfo(handler.userID) // this user's row
	if !found {
		return handler.write("ERROR COULD NOT READ DETAILS")
	}
	return handler.writeAll("DETAILS", "Name: "+name, "UUID: "+uuid)
}

/*
 * Method: deleteUserCommand
 *
 * Purpose: "/delete": deletes the user's account after they confirm their
 *   password, then tells the client to shut down.
 *
 * Pre-condition:  the user is logged in.
 * Post-condition: on success the account is gone.
 * Returns: a network or read error, else nil.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 */
func (handler *ClientHandler) deleteUserCommand() error {
	password, askError := handler.ask("ENTER Password") // confirmation password
	if askError != nil {
		return askError
	}

	storedHash, found := handler.database.search(handler.userID) // hash of the real password
	if !found || bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(password)) != nil {
		return handler.write("INCORRECT PASSWORD")
	}
	if deleteError := handler.database.deleteUser(handler.userID); deleteError != nil {
		log.Println("could not delete user:", deleteError)
		return handler.write("ERROR COULD NOT DELETE USER")
	}
	return handler.writeAll("REMOVING USER", shutdownMarker)
}

/*
 * Method: addUserCommand
 *
 * Purpose: "/add": adds a contact. The user must give the contact's
 *   username AND UUID; the UUID proves they were given permission.
 *
 * Pre-condition:  the user is logged in.
 * Post-condition: on success the contact was added.
 * Returns: a network or read error, else nil.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 */
func (handler *ClientHandler) addUserCommand() error {
	name, askError := handler.ask("ENTER ContactName") // username to add
	if askError != nil {
		return askError
	}
	uuid, askError := handler.ask("ENTER UUID") // that user's secret UUID
	if askError != nil {
		return askError
	}

	if !handler.database.checkContact(name, uuid) {
		return handler.write("no contact")
	}
	if addError := handler.database.addContact(handler.userID, name); addError != nil {
		return handler.write("Could not add contact (already in your list?)")
	}
	return handler.write("Contact Added")
}

/*
 * Method: getContactsCommand
 *
 * Purpose: "/contacts": lists the user's contacts, numbered.
 *
 * Pre-condition:  the user is logged in.
 * Post-condition: the list was sent.
 * Returns: a network error if writing failed, else nil.
 *
 * Parameters:
 *   handler - (in) the handler (method receiver)
 */
func (handler *ClientHandler) getContactsCommand() error {
	contacts, listError := handler.database.searchContactList(handler.userID) // the user's contact names
	if listError != nil {
		return handler.write("Couldn't get contacts (maybe empty?).")
	}
	if len(contacts) == 0 {
		return handler.write("No Contacts Found")
	}
	for index, contact := range contacts { // numbered from 1
		if writeError := handler.write(fmt.Sprintf("%d. %s", index+1, contact)); writeError != nil {
			return writeError
		}
	}
	return nil
}

/*
 * Method: getMessages
 *
 * Purpose: "/history": shows the messages stored while the user was offline,
 *   then deletes them from the database so they are shown only once.
 *
 * Pre-condition:  the user is logged in.
 * Post-condition: the stored messages were sent and removed, or the user was
 *                 told there are none.
 * Returns: a network error if writing failed, else nil.
 *
 * Parameters:
 *   handler - (in/out) the handler (method receiver)
 *   history - (in/out) the unread messages; emptied once shown
 */
func (handler *ClientHandler) getMessages(history *[]historyRow) error {
	if len(*history) == 0 {
		return handler.write("You have No Messages")
	}
	for _, row := range *history { // oldest first
		line := messagePrefix + "[" + row.sentAt + "] " + row.sender + " : " + row.message // formatted chat line
		if writeError := handler.write(line); writeError != nil {
			return writeError
		}
	}
	if deleteError := handler.database.deleteHistory(handler.userID); deleteError != nil {
		log.Println("could not clear history:", deleteError)
	}
	*history = nil
	return nil
}

/*
 * Method: getCommands
 *
 * Purpose: "help": lists the available commands.
 *
 * Pre-condition:  none.
 * Post-condition: the list was sent.
 * Returns: a network error if writing failed, else nil.
 *
 * Parameters:
 *   handler - (in) the handler (method receiver)
 */
func (handler *ClientHandler) getCommands() error {
	return handler.writeAll("Commands", "@Username Message", "/Details", "/Add", "/Contacts",
		"/History", "/Clear", "/Delete")
}

/*
 * Method: clearCommand
 *
 * Purpose: "/clear": tells the client to clear its screen and shows the
 *   welcome lines again.
 *
 * Pre-condition:  none.
 * Post-condition: the lines were sent.
 * Returns: a network error if writing failed, else nil.
 *
 * Parameters:
 *   handler - (in) the handler (method receiver)
 */
func (handler *ClientHandler) clearCommand() error {
	return handler.writeAll(clearMarker, "WELCOME TO THE MAIN PAGE", "(press help for commands or quit to exit)")
}
