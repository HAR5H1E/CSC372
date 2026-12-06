/*
 * db_manager.go
 *
 * Type:         DBManager
 * Author:       Harshvardhan Kaul; Nguyen Do
 * Package:      main (the server program)
 * Depends on:   crypto/subtle, database/sql, errors, fmt, log (standard
 *               library); modernc.org/sqlite (pure-Go SQLite driver)
 * Inheritance:  none (Go has no class inheritance)
 *
 * Purpose: All reads and writes of the SQLite database "Users.db" go
 *   through this type, There are three
 *   tables:
 *     users       (userID PRIMARY KEY, Password = bcrypt hash, numID = UUID)
 *     contacts    (userID, ContactID), both foreign keys to users with
 *                 ON DELETE CASCADE, and UNIQUE(userID, ContactID)
 *     chatHistory (userID = sender, ContactID = recipient, Message, DateTime)
 *   Every statement is a prepared statement with "?" placeholders, so user
 *   input can never change the SQL (no SQL injection).
 *
 *
 * Public constants: none.
 * Public variables: none.
 * Constructors:     openDBManager(path)
 * Methods:          close, createUserTable, createContactTable,
 *                   createChatHisTable, insertRow, search, userExists,
 *                   getInfo, checkContact, addContact, searchContactList,
 *                   isContact, deleteUser, insertChatRow, searchHistory,
 *                   deleteHistory
 */
package main

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log"

	_ "modernc.org/sqlite" // registers the "sqlite" driver with database/sql
)

// historyRow is one stored offline message.
type historyRow struct {
	sender    string // username of the person who sent the message
	recipient string // username of the person it was sent to
	message   string // the text of the message
	sentAt    string // when it was sent, formatted "yyyy-MM-dd HH:mm"
}

// DBManager wraps the SQLite database; see the block comment at the top of the file.
type DBManager struct {
	database *sql.DB // the open database (pool limited to one connection)
}

/*
 * Function: openDBManager
 *
 * Purpose: Constructor. Opens (creating if needed) the SQLite database file
 *   and turns on foreign-key enforcement for the connection
 *
 * Pre-condition:  path names a file in a writable folder.
 * Post-condition: the database is open; no tables have been created yet.
 * Returns: the manager, or an error if the file cannot be opened.
 *
 * Parameters:
 *   path - (in) file name of the database, for example "Users.db"
 */
func openDBManager(path string) (*DBManager, error) {
	dataSource := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)" // driver options in the file URI
	database, openError := sql.Open("sqlite", dataSource)                                // the database handle
	if openError != nil {
		return nil, openError
	}
	database.SetMaxOpenConns(1) // one-at-a-time access

	if pingError := database.Ping(); pingError != nil {
		database.Close()
		return nil, pingError
	}
	return &DBManager{database: database}, nil
}

/*
 * Method: close
 *
 * Purpose: Closes the database.
 *
 * Pre-condition:  none.
 * Post-condition: the manager must not be used again.
 * Returns: an error if closing failed, otherwise nil.
 *
 * Parameters:
 *   manager - (in/out) the manager (method receiver)
 */
func (manager *DBManager) close() error {
	return manager.database.Close()
}

/*
 * Method: createUserTable
 *
 * Purpose: Creates the users table if it does not exist.
 *
 * Pre-condition:  the database is open.
 * Post-condition: the table exists.
 * Returns: nil on success, otherwise the database error.
 *
 * Parameters:
 *   manager - (in/out) the manager (method receiver)
 */
func (manager *DBManager) createUserTable() error {
	_, execError := manager.database.Exec("CREATE TABLE IF NOT EXISTS users (" +
		"userID TEXT PRIMARY KEY, " +
		"Password TEXT NOT NULL, " +
		"numID TEXT NOT NULL);")
	return execError
}

/*
 * Method: createContactTable
 *
 * Purpose: Creates the contacts table if it does not exist. Deleting a user
 *   automatically deletes their contact rows (ON DELETE CASCADE).
 *
 * Pre-condition:  the users table exists.
 * Post-condition: the table exists.
 * Returns: nil on success, otherwise the database error.
 *
 * Parameters:
 *   manager - (in/out) the manager (method receiver)
 */
func (manager *DBManager) createContactTable() error {
	_, execError := manager.database.Exec("CREATE TABLE IF NOT EXISTS contacts (" +
		"userID TEXT NOT NULL, " +
		"ContactID TEXT NOT NULL, " +
		"FOREIGN KEY (userID) REFERENCES users(userID) ON DELETE CASCADE, " +
		"FOREIGN KEY (ContactID) REFERENCES users(userID) ON DELETE CASCADE, " +
		"UNIQUE(userID, ContactID));")
	return execError
}

/*
 * Method: createChatHisTable
 *
 * Purpose: Creates the table that stores messages sent to users who were
 *   offline.
 *
 * Pre-condition:  the database is open.
 * Post-condition: the table exists.
 * Returns: nil on success, otherwise the database error.
 *
 * Parameters:
 *   manager - (in/out) the manager (method receiver)
 */
func (manager *DBManager) createChatHisTable() error {
	_, execError := manager.database.Exec("CREATE TABLE IF NOT EXISTS chatHistory (" +
		"userID TEXT NOT NULL, " +
		"ContactID TEXT NOT NULL, " +
		"Message TEXT NOT NULL, " +
		"DateTime TEXT NOT NULL);")
	return execError
}

/*
 * Method: insertRow
 *
 * Purpose: Adds a new user row.
 *
 * Pre-condition:  the username is not already taken.
 * Post-condition: the user exists in the users table.
 * Returns: nil on success, otherwise the database error (for example a
 *          duplicate username).
 *
 * Parameters:
 *   manager      - (in/out) the manager (method receiver)
 *   name         - (in) the username
 *   passwordHash - (in) the bcrypt hash of the password (never the password)
 *   uuid         - (in) the user's UUID, used to authorise contact requests
 */
func (manager *DBManager) insertRow(name string, passwordHash string, uuid string) error {
	_, execError := manager.database.Exec(
		"INSERT INTO users (userID, Password, numID) VALUES (?, ?, ?)", name, passwordHash, uuid)
	return execError
}

/*
 * Method: search
 *
 * Purpose: Looks up a user's stored password hash.
 *
 * Pre-condition:  none.
 * Post-condition: the database is not changed.
 * Returns: the hash and true if the user exists; "" and false if not (or if
 *          the database failed, which is also logged).
 *
 * Parameters:
 *   manager - (in) the manager (method receiver)
 *   name    - (in) the username to look up
 */
func (manager *DBManager) search(name string) (string, bool) {
	var passwordHash string // hash read from the row
	scanError := manager.database.QueryRow("SELECT Password FROM users WHERE userID = ?", name).Scan(&passwordHash)
	if scanError != nil {
		if !errors.Is(scanError, sql.ErrNoRows) {
			log.Println("database error:", scanError)
		}
		return "", false
	}
	return passwordHash, true
}

/*
 * Method: userExists
 *
 * Purpose: Tells whether a username is already registered.
 *   If the database fails the answer is "exists",
 *   so a failure can never let a duplicate name through.
 *
 * Pre-condition:  none.
 * Post-condition: the database is not changed.
 * Returns: true if the name is taken (or the lookup failed).
 *
 * Parameters:
 *   manager - (in) the manager (method receiver)
 *   name    - (in) the username to check
 */
func (manager *DBManager) userExists(name string) bool {
	var found int // set to 1 if the row exists
	scanError := manager.database.QueryRow("SELECT 1 FROM users WHERE userID = ?", name).Scan(&found)
	if errors.Is(scanError, sql.ErrNoRows) {
		return false
	}
	if scanError != nil {
		log.Println("database error:", scanError)
	}
	return true
}

/*
 * Method: getInfo
 *
 * Purpose: Reads a user's name and UUID.
 *
 * Pre-condition:  none.
 * Post-condition: the database is not changed.
 * Returns: the username, the UUID, and true if the user exists; otherwise
 *          empty strings and false.
 *
 * Parameters:
 *   manager - (in) the manager (method receiver)
 *   name    - (in) the username to look up
 */
func (manager *DBManager) getInfo(name string) (string, string, bool) {
	var userName, uuid string // values read from the row
	scanError := manager.database.QueryRow("SELECT userID, numID FROM users WHERE userID = ?", name).Scan(&userName, &uuid)
	if scanError != nil {
		if !errors.Is(scanError, sql.ErrNoRows) {
			log.Println("database error:", scanError)
		}
		return "", "", false
	}
	return userName, uuid, true
}

/*
 * Method: checkContact
 *
 * Purpose: Checks that a UUID really belongs to a username. This is what
 *   authorises adding someone as a contact: you must know their UUID. The
 *   comparison takes the same time whether or not the first characters match.
 *
 * Pre-condition:  none.
 * Post-condition: the database is not changed.
 * Returns: true if the user exists and the UUID matches.
 *
 * Parameters:
 *   manager - (in) the manager (method receiver)
 *   name    - (in) the username of the would-be contact
 *   uuid    - (in) the UUID that was supplied
 */
func (manager *DBManager) checkContact(name string, uuid string) bool {
	_, storedUUID, found := manager.getInfo(name) // the real UUID of that user
	if !found {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(uuid), []byte(storedUUID)) == 1
}

/*
 * Method: addContact
 *
 * Purpose: Adds "contact" to the contact list of "name".
 *
 * Pre-condition:  both users exist (a foreign key enforces this).
 * Post-condition: the contact row exists.
 * Returns: nil on success, otherwise the database error (for example the
 *          contact was already added).
 *
 * Parameters:
 *   manager - (in/out) the manager (method receiver)
 *   name    - (in) the user whose list grows
 *   contact - (in) the user being added
 */
func (manager *DBManager) addContact(name string, contact string) error {
	_, execError := manager.database.Exec("INSERT INTO contacts (userID, ContactID) VALUES (?, ?)", name, contact)
	return execError
}

/*
 * Method: searchContactList
 *
 * Purpose: Lists a user's contacts.
 *
 * Pre-condition:  none.
 * Post-condition: the database is not changed.
 * Returns: the contact names (possibly none), or an error.
 *
 * Parameters:
 *   manager - (in) the manager (method receiver)
 *   name    - (in) the user whose contacts are wanted
 */
func (manager *DBManager) searchContactList(name string) ([]string, error) {
	rows, queryError := manager.database.Query("SELECT ContactID FROM contacts WHERE userID = ?", name) // result rows
	if queryError != nil {
		return nil, queryError
	}
	defer rows.Close()

	var contacts []string // names collected so far
	for rows.Next() {
		var contact string // one contact name
		if scanError := rows.Scan(&contact); scanError != nil {
			return nil, scanError
		}
		contacts = append(contacts, contact)
	}
	return contacts, rows.Err()
}

/*
 * Method: isContact
 *
 * Purpose: Tells whether "recipient" is in the contact list of "name"
 *
 * Pre-condition:  none.
 * Post-condition: the database is not changed.
 * Returns: true if the contact row exists.
 *
 * Parameters:
 *   manager   - (in) the manager (method receiver)
 *   name      - (in) the user whose list is checked
 *   recipient - (in) the username looked for
 */
func (manager *DBManager) isContact(name string, recipient string) bool {
	var found int // set to 1 if the row exists
	scanError := manager.database.QueryRow(
		"SELECT 1 FROM contacts WHERE userID = ? AND ContactID = ?", name, recipient).Scan(&found)
	if scanError != nil && !errors.Is(scanError, sql.ErrNoRows) {
		log.Println("database error:", scanError)
	}
	return scanError == nil
}

/*
 * Method: deleteUser
 *
 * Purpose: Deletes a user. Their contact rows disappear too (cascade).
 *
 * Pre-condition:  none.
 * Post-condition: the user no longer exists.
 * Returns: nil on success, otherwise the database error.
 *
 * Parameters:
 *   manager - (in/out) the manager (method receiver)
 *   name    - (in) the user to delete
 */
func (manager *DBManager) deleteUser(name string) error {
	_, execError := manager.database.Exec("DELETE FROM users WHERE userID = ?", name)
	return execError
}

/*
 * Method: insertChatRow
 *
 * Purpose: Stores a message for a user who is offline.
 *
 * Pre-condition:  none.
 * Post-condition: the message is stored.
 * Returns: nil on success, otherwise the database error.
 *
 * Parameters:
 *   manager - (in/out) the manager (method receiver)
 *   sender  - (in) username of the sender
 *   contact - (in) username of the recipient
 *   message - (in) the text
 *   sentAt  - (in) the formatted timestamp
 */
func (manager *DBManager) insertChatRow(sender string, contact string, message string, sentAt string) error {
	_, execError := manager.database.Exec(
		"INSERT INTO chatHistory (userID, ContactID, Message, DateTime) VALUES (?, ?, ?, ?)",
		sender, contact, message, sentAt)
	return execError
}

/*
 * Method: searchHistory
 *
 * Purpose: Reads every stored message addressed to a user, oldest first.
 *
 * Pre-condition:  none.
 * Post-condition: the database is not changed.
 * Returns: the messages (possibly none), or an error.
 *
 * Parameters:
 *   manager - (in) the manager (method receiver)
 *   name    - (in) the recipient
 */
func (manager *DBManager) searchHistory(name string) ([]historyRow, error) {
	rows, queryError := manager.database.Query(
		"SELECT userID, ContactID, Message, DateTime FROM chatHistory WHERE ContactID = ? ORDER BY rowid", name) // result rows
	if queryError != nil {
		return nil, queryError
	}
	defer rows.Close()

	var history []historyRow // messages collected so far
	for rows.Next() {
		var row historyRow // one stored message
		if scanError := rows.Scan(&row.sender, &row.recipient, &row.message, &row.sentAt); scanError != nil {
			return nil, scanError
		}
		history = append(history, row)
	}
	return history, rows.Err()
}

/*
 * Method: deleteHistory
 *
 * Purpose: Deletes every stored message addressed to a user (done after the
 *   user has read them).
 *
 * Pre-condition:  none.
 * Post-condition: no stored messages remain for that recipient.
 * Returns: nil on success, otherwise the database error.
 *
 * Parameters:
 *   manager - (in/out) the manager (method receiver)
 *   name    - (in) the recipient
 */
func (manager *DBManager) deleteHistory(name string) error {
	_, execError := manager.database.Exec("DELETE FROM chatHistory WHERE ContactID = ?", name)
	if execError != nil {
		return fmt.Errorf("deleting history: %w", execError)
	}
	return nil
}
