package main

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Only one switcher per user may run. On Unix it listens on a private Unix
// domain socket in the data directory; on Windows it listens on loopback and
// records its address in instance.addr (falling back to the legacy fixed port
// so upgrades from v0.5.0 and earlier still replace the running process).
const instancePort = "127.0.0.1:47823"

const (
	helloPrefix        = "claude-account-switcher "
	instanceSecretFile = "instance.secret"
	instanceAddrFile   = "instance.addr"
	instanceSockFile   = "instance.sock"
)

func writeInstanceSecret(dir string) string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		log.Printf("instance secret: %v", err)
		return ""
	}
	secret := hex.EncodeToString(raw[:])
	if err := writeFileAtomic(filepath.Join(dir, instanceSecretFile), []byte(secret)); err != nil {
		log.Printf("write instance secret: %v", err)
		// Keep the in-memory secret so serveInstance fails closed instead of
		// accepting unauthenticated quit requests.
		return secret
	}
	return secret
}

func readInstanceSecret(dir string) string {
	if dir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, instanceSecretFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func removeInstanceSecret(dir string) {
	if dir != "" {
		_ = os.Remove(filepath.Join(dir, instanceSecretFile))
		_ = os.Remove(filepath.Join(dir, instanceAddrFile))
		if runtime.GOOS != "windows" {
			_ = os.Remove(filepath.Join(dir, instanceSockFile))
		}
	}
}

func readInstanceAddr(dir string) string {
	if dir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, instanceAddrFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func writeInstanceAddr(dir, addr string) {
	if dir == "" || addr == "" {
		return
	}
	if err := writeFileAtomic(filepath.Join(dir, instanceAddrFile), []byte(addr)); err != nil {
		log.Printf("write instance addr: %v", err)
	}
}

// lockInstance takes the single-instance lock for this user, taking over from
// an older switcher that is running (including legacy v0.5.0 on instancePort).
// It fails when a switcher of this version or a newer one is already running.
func lockInstance(legacyAddr, dir string) (net.Listener, bool) {
	secret := readInstanceSecret(dir)

	// 1. On Unix, prefer a private per-user Unix domain socket in dir.
	if runtime.GOOS != "windows" && dir != "" {
		sock := filepath.Join(dir, instanceSockFile)
		if _, err := os.Stat(sock); err == nil {
			switch helloNetwork("unix", sock, version, secret) {
			case "quit":
				log.Print("an older switcher is running, it is quitting")
				waitForShutdown("unix", sock)
			case "stay":
				log.Print("already running")
				return nil, false
			default:
				// Stale socket left after a crash.
				_ = os.Remove(sock)
			}
		}
		// Seamless upgrade from v0.5.0 or earlier that still held legacyAddr.
		if !replaceLegacyInstance(legacyAddr, secret) {
			return nil, false
		}
		l, err := net.Listen("unix", sock)
		if err == nil {
			_ = os.Chmod(sock, 0o600)
			return l, true
		}
		log.Printf("unix instance socket %s: %v (falling back to tcp)", sock, err)
	}

	// 2. Check our per-user recorded TCP address (Windows or Unix fallback).
	if saved := readInstanceAddr(dir); saved != "" && saved != legacyAddr {
		switch hello(saved, version, secret) {
		case "quit":
			log.Print("an older switcher is running, it is quitting")
			waitForShutdown("tcp", saved)
		case "stay":
			log.Print("already running")
			return nil, false
		}
	}

	// 3. Try taking legacyAddr directly (or replacing an older switcher on it).
	if l, err := net.Listen("tcp", legacyAddr); err == nil {
		writeInstanceAddr(dir, l.Addr().String())
		return l, true
	}
	if !replaceLegacyInstance(legacyAddr, secret) {
		return nil, false
	}
	if l, err := net.Listen("tcp", legacyAddr); err == nil {
		writeInstanceAddr(dir, l.Addr().String())
		return l, true
	}
	// If legacyAddr is occupied by another app or another OS user, bind an
	// ephemeral loopback port recorded in this user's private data directory.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Printf("listen instance port: %v", err)
		return nil, false
	}
	writeInstanceAddr(dir, l.Addr().String())
	return l, true
}

func replaceLegacyInstance(legacyAddr, secret string) bool {
	if legacyAddr == "" {
		return true
	}
	switch hello(legacyAddr, version, secret) {
	case "quit":
		log.Print("an older switcher is running, it is quitting")
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if l, err := net.Listen("tcp", legacyAddr); err == nil {
				_ = l.Close()
				return true
			}
		}
		log.Print("the running switcher did not quit")
		return false
	case "stay":
		// If we had no secret or it matched, another same/newer switcher of
		// ours is running on the legacy port.
		if secret != "" {
			log.Print("already running")
			return false
		}
		// Another user's instance or pre-secret instance may hold the port;
		// only block if we're on Windows without a separate per-user socket.
		if runtime.GOOS == "windows" {
			log.Print("already running")
			return false
		}
		return true
	default:
		// If nothing answered on TCP, either nothing is listening or a very old
		// (<0.3.3) switcher is holding the port. Distinguish by checking if TCP
		// actually connects.
		if conn, err := net.DialTimeout("tcp", legacyAddr, 500*time.Millisecond); err == nil {
			_ = conn.Close()
			log.Print("a switcher from before 0.3.3 or another service is holding the legacy port")
			if runtime.GOOS == "windows" {
				askToQuitOld()
			}
			return false
		}
		return true
	}
}

func waitForShutdown(network, addr string) {
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		conn, err := net.DialTimeout(network, addr, 500*time.Millisecond)
		if err != nil {
			if network == "unix" {
				_ = os.Remove(addr)
			}
			return
		}
		_ = conn.Close()
	}
}

// hello tells the switcher holding addr this version and optional secret, and
// returns its answer, "quit" or "stay", or "" when it does not answer.
func hello(addr, v, secret string) string {
	return helloNetwork("tcp", addr, v, secret)
}

func helloNetwork(network, addr, v, secret string) string {
	conn, err := net.DialTimeout(network, addr, 2*time.Second)
	if err != nil {
		return ""
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	msg := helloPrefix + v
	if secret != "" {
		msg += " " + secret
	}
	if _, err := conn.Write([]byte(msg + "\n")); err != nil {
		return ""
	}
	answer, _ := bufio.NewReader(io.LimitReader(conn, 64)).ReadString('\n')
	return strings.TrimSpace(answer)
}

func secretAuthorized(expected, got string) bool {
	if expected == "" {
		return true
	}
	return len(got) == len(expected) && subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

// serveInstance answers hellos on the lock and calls quit, once, when an
// authorized newer version says hello.
func serveInstance(l net.Listener, secret string, quit func()) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		line, _ := bufio.NewReader(io.LimitReader(conn, 1024)).ReadString('\n')
		rest, ok := strings.CutPrefix(line, helloPrefix)
		v, gotSecret, _ := strings.Cut(strings.TrimSpace(rest), " ")
		if ok && secretAuthorized(secret, gotSecret) && newerVersion(v, version) {
			conn.Write([]byte("quit\n"))
			conn.Close()
			log.Printf("version %s started, quitting", v)
			quit()
			return
		}
		conn.Write([]byte("stay\n"))
		conn.Close()
	}
}
