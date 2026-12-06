# ChatServer (Go port)

A multi-user chat application with user accounts, contact lists, and direct
messaging over raw TCP. This is a Go port of the Java project (`mainServer`,
`ClientHandlerThread`, `DBManager`, `ClientServer`). Passwords are hashed with
bcrypt, and users, contacts and offline messages are stored in SQLite.

## Layout

| Go file | Java class it replaces |
|---|---|
| `server/main_server.go` | `mainServer` |
| `server/client_handler.go` | `ClientHandlerThread` |
| `server/db_manager.go` | `DBManager` |
| `client/client.go` | `ClientServer` |
| `server/server_test.go` | (new) end-to-end tests |

## Requirements

- Go 1.22 or newer
- Internet access for the first build, to download two modules:
  - `modernc.org/sqlite` (pure Go, no C compiler needed)
  - `golang.org/x/crypto` (bcrypt)

First-time setup, from this folder:

```
go mod tidy
```

## Run

```
go run ./server                       # listens on :3000, database Users.db
go run ./server -addr :4000 -db chat.db

go run ./client                       # connects to localhost:3000
go run ./client -addr 192.168.1.20:3000
```

Test (starts real servers on random ports with temporary databases):

```
go test -race ./server
```

## Usage

On connecting, the server asks **LOGIN OR REGISTER** (type `register` or
`login`; type `back` at any prompt to return).

| Command | Description |
|---|---|
| `@username message` | Send a direct message to a contact; stored if they are offline |
| `/add` | Add a contact: prompts for their username and UUID |
| `/contacts` | List your contacts |
| `/details` | Show your username and UUID |
| `/history` | Show messages received while you were offline (shown once) |
| `/clear` | Clear the screen |
| `/delete` | Delete your account (asks for your password) |
| `help` | List the commands |
| `quit` | Disconnect (typed in the client) |

Registering gives you a UUID. Share it with people you want as contacts: it is
required to add you. Five wrong logins close the connection, a user cannot be
logged in twice, and idle users are dropped after 15 minutes.

## Protocol

Same strings as the Java version, sent as lines of text ending in `\n` (Java
sent `String` objects through `ObjectOutputStream`). Control strings:
`r--ShutDown--r`, `r--Clear--r`, `r--EmpList--r`, and the prefix `r-m-r`
marking a chat message.

## Differences from the Java version

Same behaviour and wording, except:

- **Client UI:** a plain terminal client instead of the Lanterna window. The
  terminal provides scrolling and pasting; arrow-key scrolling and Tab-paste
  are gone. (A full-screen UI would need a library such as `tview`.)
- **Server clipboard removed:** Java's `/details` copied the UUID to the
  *server* machine's clipboard, which is useless to a remote user.
- **Safer concurrency:** all writes to a user's socket go through one mutex,
  and "is this user already logged in" is checked and recorded atomically.
- **Small fixes:**
  - usernames with spaces or empty names are refused (they break `@name`);
  - passwords over 72 bytes are refused (bcrypt ignores the rest);
  - `/add` reports a duplicate instead of printing "Contact Added" first;
  - `/history` with nothing waiting says "You have No Messages";
  - an unknown `/command` answers "Incorrect format" instead of silence;
  - offline messages are returned oldest first.

## Known limitations

- No transport encryption: passwords and messages cross the network in plain
  text. Do not use over an untrusted network.
- Contacts are one-way: `/add` lets *you* message that person (the same as the
  Java code, although its README says "mutual").
- The server has no graceful shutdown.
