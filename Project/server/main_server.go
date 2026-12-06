/*
 * main_server.go
 *
 * Author:     Harshvardhan Kaul; Nguyen Do
 * Course:     CS 372
 * Assignment: Project - Part 3, Creative Program
 * Instructor: Dr.Mcann
 * TAs:        -
 * Due date:   December 6, 2026
 *
 * PROBLEM DESCRIPTION
 *   The server half of a multi-user chat application with user accounts,
 *   contact lists and direct messaging. Users register or log in
 *   (passwords are stored only as bcrypt hashes), receive a secret UUID,
 *   add each other as contacts by exchanging UUIDs, and send each other
 *   direct messages. Messages for users who are offline are stored in
 *   SQLite and shown the next time they ask for their /history.
 *
 * TECHNIQUES USED
 *   - One goroutine per connection.
 *   - A mutex-protected registry of logged-in users .
 *   - SQLite storage through database/sql with prepared statements.
 *   - bcrypt password hashing (golang.org/x/crypto/bcrypt).
 *   - A line-based text protocol over TCP, with the same control strings as.
 *   - Idle timeout implemented with a read deadline .
 *
 * OPERATIONAL REQUIREMENTS
 *   Language: Go .
 *   Packages: standard library, plus modernc.org/sqlite (pure Go, needs no C
 *             compiler) and golang.org/x/crypto/bcrypt. The first build needs
 *             internet access to download them ("go mod download").
 *   Run:      go run ./server                      (port 3000, file Users.db)
 *             go run ./server -addr :4000 -db chat.db
 *   Tests:    go test -race ./server
 *   Input:    users connect over TCP (see the client program). The database
 *             file "Users.db" is created in the folder the server runs from.
 *
 * FEATURES NOT INCLUDED / KNOWN LIMITATIONS
 *   - No transport encryption: everything, including passwords, crosses the
 *     network in plain text. Do not expose the port to untrusted networks.
 *   - Contacts are one-way: /add only lets YOU message that person.
 *   - A user is dropped after 15 minutes without sending anything.
 *   - The server has no graceful shutdown; Ctrl+C stops it immediately.
 *   - Lines longer than 4096 bytes disconnect the sender.
 */
package main

import (
	"errors"
	"flag"
	"log"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// ChatServer holds what every connection needs and accepts the connections.
type ChatServer struct {
	database     *DBManager       // shared database access
	sessions     *sessionRegistry // logged-in users
	idleTimeout  time.Duration    // idle time allowed before a user is dropped
	passwordCost int              // bcrypt work factor (tests lower it to run quickly)
}

/*
 * Function: newChatServer
 *
 * Purpose: Constructor. Creates a server with an empty table of logged-in
 *   users, the standard 15-minute idle timeout and the default bcrypt cost.
 *
 * Pre-condition:  database is open and its tables exist.
 * Post-condition: the server is ready for serve to be called.
 * Returns: a pointer to the new ChatServer.
 *
 * Parameters:
 *   database - (in) the shared database manager
 */
func newChatServer(database *DBManager) *ChatServer {
	return &ChatServer{
		database:     database,
		sessions:     newSessionRegistry(),
		idleTimeout:  defaultIdleTimeout,
		passwordCost: bcrypt.DefaultCost,
	}
}

/*
 * Method: serve
 *
 * Purpose: The accept loop. Each new connection gets its own ClientHandler
 *   running in its own goroutine. It returns when the listener is closed.
 *
 * Pre-condition:  listener is open.
 * Post-condition: the listener is closed.
 * Returns: nil when the listener was closed normally, otherwise nothing
 *          (unexpected accept errors are logged and the loop continues).
 *
 * Parameters:
 *   server   - (in) the server (method receiver)
 *   listener - (in) the listening socket
 */
func (server *ChatServer) serve(listener net.Listener) error {
	for {
		connection, acceptError := listener.Accept() // the next user, or an error
		if acceptError != nil {
			if errors.Is(acceptError, net.ErrClosed) {
				return nil
			}
			log.Println("accept error:", acceptError)
			time.Sleep(50 * time.Millisecond)
			continue
		}

		log.Println("Found a User !:", connection.RemoteAddr())
		handler := newClientHandler(connection, server.database, server.sessions, server.idleTimeout, server.passwordCost) // this user's handler
		go handler.run()
	}
}

/*
 * Function: main
 *
 * Purpose: Opens the database, creates the tables if needed, starts
 *   listening, and serves connections until the process is stopped.
 *
 * Pre-condition:  none.
 * Post-condition: none (runs until stopped; exits with status 1 on startup errors).
 * Returns: nothing.
 *
 * Parameters: none (options come from the command line).
 */
func main() {
	address := flag.String("addr", ":3000", "TCP address to listen on")   // listen address
	databasePath := flag.String("db", "Users.db", "SQLite database file") // where accounts and messages are stored
	flag.Parse()

	database, openError := openDBManager(*databasePath) // the open database
	if openError != nil {
		log.Println("cannot open database:", openError)
		os.Exit(1)
	}
	defer database.close()

	for _, createTable := range []func() error{ // the three tables, created if missing
		database.createUserTable, database.createContactTable, database.createChatHisTable} {
		if createError := createTable(); createError != nil {
			log.Println("cannot create table:", createError)
			os.Exit(1)
		}
	}

	listener, listenError := net.Listen("tcp", *address) // the listening socket
	if listenError != nil {
		log.Println(listenError)
		os.Exit(1)
	}
	log.Println("SERVER RUNNING AT", listener.Addr())

	newChatServer(database).serve(listener)
}
