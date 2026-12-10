# Understanding `main.go`

This document walks through `main.go` from the first line to the last, explaining
every Go concept it uses. The program opens `input_files/company_policy.txt`,
reads it in 4 KB chunks, and prints the contents to the terminal.

---

## The annotated program

Here is the same code from `main.go`, reformatted with `gofmt` and with comments
explaining each piece:

```go
package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
)

func retrive_contents() {
	// os.Open returns two values: a *os.File and an error.
	file, err := os.Open(filepath.Join("input_files", "company_policy.txt"))

	// Idiomatic Go: handle the error immediately.
	if err != nil {
		log.Fatal("Some thing went wrong")
	}

	// Run file.Close() when this function returns, no matter where it returns.
	defer file.Close()

	// Create a 4096-byte slice to use as a read buffer.
	buf := make([]byte, 4096)

	for {
		// Read fills buf and reports how many bytes it actually read.
		n, err := file.Read(buf)

		// Print only the bytes that were filled (not the whole buffer).
		if n > 0 {
			fmt.Print(string(buf[:n]))
		}

		// io.EOF is the normal "end of file" signal, not a real failure.
		if err == io.EOF {
			break
		}

		// Any other error is a real problem.
		if err != nil {
			log.Fatal("File reading interupted")
		}
	}
}

func main() {
	retrive_contents()
}
```

The original file works the same way; this version only fixes indentation and
spacing. Go is whitespace-insensitive in most places, but `gofmt` enforces one
standard style (`gofmt -w main.go`).

---

## 1. `package main`

```go
package main
```

Every Go file belongs to a **package**. There are two kinds:

- **Executable programs** use `package main` and must contain a `func main()`.
  That function is the entry point — the program starts there.
- **Libraries** use any other package name (for example `package math`) and are
  imported by other code instead of being run directly.

Because this file says `package main`, you can run it with:

```bash
go run main.go
```

or build a binary with `go build main.go`.

---

## 2. `import` — pulling in other packages

```go
import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
)
```

The `import` block lists the packages this file uses. The name in quotes is the
**import path**, and the last part is the package name you use in code
(`filepath`, not `path/filepath`).

| Import | Purpose in this program |
| --- | --- |
| `fmt` | `fmt.Print` writes text to standard output (the terminal). |
| `io` | Provides `io.EOF`, the sentinel error meaning "end of file". |
| `log` | `log.Fatal` prints a timestamped message to standard error and exits. |
| `os` | `os.Open` opens a file from the operating system. |
| `path/filepath` | `filepath.Join` builds a path using the correct separator for the OS. |

Two rules worth remembering:

1. **Unused imports are a compile error.** If you import a package and never use
   it, the program will not build. (`goimports` or most editors remove them.)
2. **`os` is the OS package.** `os.Open` works on files; `os.Exit` ends the
   program; `os.Args` holds command-line arguments.

---

## 3. Declaring a function

```go
func retrive_contents() {
	...
}
```

- `func` starts a function declaration.
- `retrive_contents` is the **name**. It is lowercase, so it is **unexported**:
  visible only inside this package. Names starting with an uppercase letter
  (like `Main`) would be exported and usable from other packages.
- `()` means it takes no parameters. This function also returns nothing.

**Naming note:** Go style is `camelCase`, not `snake_case`. The idiomatic name
here would be `retrieveContents` (and "retrieve" has an `ie`). The compiler does
not care, but `golint`/`revive` and other Go developers will.

---

## 4. Opening a file: multiple return values

```go
file, err := os.Open(filepath.Join("input_files", "company_policy.txt"))
```

### `filepath.Join`

```go
filepath.Join("input_files", "company_policy.txt")
```

Joins path elements with the OS-specific separator (`/` on Linux/macOS, `\` on
Windows), producing `input_files/company_policy.txt`. It is safer than
concatenating strings or hard-coding slashes.

### `os.Open` returns **two** values

```go
func Open(name string) (*os.File, error)
```

- `*os.File` is a **pointer** to an `os.File` — a handle to the opened file.
  `*` means "pointer to"; the actual file object lives elsewhere in memory.
- `error` is a built-in **interface** type. It is `nil` when everything worked,
  or a non-nil value describing what went wrong.

Many Go functions return `(result, error)`. This is Go's main error-handling
pattern — there are no exceptions or `try`/`catch`.

### `:=` — short variable declaration

```go
file, err := ...
```

`:=` declares and initializes variables in one step, inferring their types:

- `file` becomes `*os.File`
- `err` becomes `error`

You can only use `:=` when at least one variable on the left is new, and only
inside a function. At package level you must use `var`.

---

## 5. Error handling with `if err != nil`

```go
if err != nil {
	log.Fatal("Some thing went wrong")
}
```

This is the most common line in Go. `err != nil` means "something failed". The
pattern is:

1. Call the function.
2. Check the error immediately.
3. Handle it (return it, log it, retry, etc.) before using the result.

If `err` is non-nil, `file` is usually `nil`, so using it would crash — that is
why the check must come before `file.Close()` or `file.Read`.

### What is `error`?

`error` is an interface with one method:

```go
type error interface {
	Error() string
}
```

Any type with an `Error() string` method satisfies it. `os.Open` returns
concrete error values such as `*fs.PathError` when the file is missing.

### `log.Fatal`

```go
log.Fatal("Some thing went wrong")
```

- Prints the message **plus a timestamp** to standard error.
- Calls `os.Exit(1)`, so the program stops immediately.
- **Deferred functions do not run** when `os.Exit` is called.

That last point matters: if a `log.Fatal` were called *after* the
`defer file.Close()`, the deferred `Close` would be skipped. In this program the
first `log.Fatal` happens before `defer`, so nothing is missed. The second one
is inside the read loop, but the OS releases the file descriptor when the
process exits anyway.

A more useful version keeps the real error:

```go
if err != nil {
	log.Fatalf("could not open policy file: %v", err)
}
```

`%v` prints the error's text. This tells you *why* it failed (missing file,
permission denied, etc.) instead of only that it failed.

---

## 6. `defer` — cleanup that always runs

```go
defer file.Close()
```

`defer` schedules a function call to run **when the surrounding function
returns** — whether it returns normally, hits a `return`, or panics.

- It guarantees the file handle is released; without `Close`, the OS keeps the
  descriptor open until the program exits.
- Multiple `defer`s run in **last-in, first-out** order.
- Arguments to a deferred call are evaluated immediately, but the call itself
  runs later.

A compact idiom is:

```go
defer file.Close()
```

Even better, check the close error when writing to a file (not needed for
read-only here):

```go
defer func() {
	if cerr := file.Close(); cerr != nil {
		log.Println("close failed:", cerr)
	}
}()
```

---

## 7. Buffers with `make`

```go
buf := make([]byte, 4096)
```

- `[]byte` is a **slice of bytes** — a growable view over an underlying array.
- `make([]byte, 4096)` allocates a slice of length 4096, filled with zero bytes.
- `make` is used for slices, maps, and channels. (`new` is a different, rarely
  used builtin that returns a pointer.)

Why 4096? It is a common block size, but any reasonable size works. A larger
buffer means fewer read calls; a smaller buffer means less memory.

A **slice** has three parts: a pointer to the array, a length (`len`), and a
capacity (`cap`). `len(buf)` is 4096.

---

## 8. The infinite loop and `break`

```go
for {
	...
}
```

A `for` with no condition loops forever. `break` exits the loop. The program
does not know the file size in advance, so it keeps reading until `Read` reports
`io.EOF`.

Go has only one loop keyword, `for`, which covers what other languages call
`while`, `do/while`, and `foreach`:

```go
for i := 0; i < 10; i++ { }   // classic loop
for condition { }             // while-style
for _, v := range slice { }   // range loop
for { }                       // infinite loop
```

---

## 9. Reading: `file.Read` and `io.EOF`

```go
n, err := file.Read(buf)
```

`Read` fills as much of `buf` as it can and returns:

- `n` — the number of bytes **actually read** (0 to `len(buf)`).
- `err` — `nil` on success, `io.EOF` at end of file, or another error.

Key subtlety: **`n` can be greater than zero while `err` is also non-nil.** The
`io.Reader` contract says you must process the `n` bytes before looking at the
error. That is why the code prints first:

```go
if n > 0 {
	fmt.Print(string(buf[:n]))
}
```

and only then checks the error.

### `io.EOF`

`io.EOF` is a package-level sentinel error value meaning "no more input". It is
not a failure; it is how a reader says "I'm done". Because it is a fixed value,
you can compare directly:

```go
if err == io.EOF {
	break
}
```

Any other non-nil error is a genuine problem, hence the second check.

Note the declaration inside the loop:

```go
n, err := file.Read(buf)
```

`:=` creates a **new** `err` scoped to the loop body; it shadows the outer `err`
from `os.Open`. The outer one is no longer needed, so this is harmless — but
shadowing is a common source of bugs in larger functions. If you wanted to
reuse the outer variable, you would declare `n` first and use `=`:

```go
var n int
n, err = file.Read(buf)
```

---

## 10. Slicing and type conversion

```go
fmt.Print(string(buf[:n]))
```

Read this inside-out:

1. `buf[:n]` is a **slice expression**: from index `0` up to, but not including,
   index `n`. It contains only the bytes that were just read, not the stale
   bytes left over from previous reads (or the zeros from `make`).
2. `string(...)` **converts** `[]byte` to `string`. In Go, this conversion copies
   the bytes and interprets them as UTF-8 text. (For ASCII like this policy
   file, that is one byte per character.)
3. `fmt.Print` writes the string to standard output **without** adding a newline.
   Use `fmt.Println` if you want a newline.

`buf[:n]` and `buf[0:n]` mean the same thing. `buf[n:]` would mean "from `n` to
the end of the slice."

---

## 11. `func main`

```go
func main() {
	retrive_contents()
}
```

`main` takes no arguments and returns nothing. It is called automatically when
the executable starts. Here it simply delegates to `retrive_contents()`.

Because `retrive_contents` is in the same package, no import or qualifier is
needed — just the function name and parentheses.

---

## Execution flow summary

1. `main()` runs and calls `retrive_contents()`.
2. `filepath.Join` builds `input_files/company_policy.txt`.
3. `os.Open` opens it for reading; `err` is checked.
4. `defer file.Close()` registers cleanup.
5. A 4096-byte buffer is allocated.
6. The loop calls `Read` repeatedly:
   - print `n` bytes,
   - stop on `io.EOF`,
   - exit with a message on any other error.
7. `retrive_contents` returns, and the deferred `Close` runs.

---

## Ideas for improvement

1. **Keep the real error message.**
   ```go
   log.Fatalf("opening file: %v", err)
   ```
   The current messages hide the cause (which is usually the most useful part).
2. **Use idiomatic naming.** `retrive_contents` → `retrieveContents`.
3. **Make the path configurable.** Accept a filename via `os.Args[1]` or a flag
   instead of hard-coding it.
4. **Use `bufio.Scanner` for lines.** If the goal is to process lines rather
   than raw bytes:
   ```go
   scanner := bufio.NewScanner(file)
   for scanner.Scan() {
       fmt.Println(scanner.Text())
   }
   if err := scanner.Err(); err != nil {
       log.Fatal(err)
   }
   ```
5. **Or skip manual buffering entirely** when you just want to print a file:
   ```go
   data, err := os.ReadFile("input_files/company_policy.txt")
   if err != nil {
       log.Fatal(err)
   }
   fmt.Print(string(data))
   ```
   Or stream it without loading it all into memory:
   ```go
   if _, err := io.Copy(os.Stdout, file); err != nil {
       log.Fatal(err)
   }
   ```
   The manual loop is still valuable as a learning exercise — it shows what
   `io.Copy` and `os.ReadFile` do under the hood.
6. **Run `gofmt`.** `gofmt -w main.go` normalizes indentation and spacing.
7. **Run `go vet`.** It catches suspicious constructs, including some
   shadowing and formatting mistakes.
