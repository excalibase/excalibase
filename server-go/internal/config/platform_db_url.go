package config

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
)

// platformDBURL is PLATFORM_DB_URL, or the contents of the file PLATFORM_DB_URL_FILE names. The
// single-host stack uses the file: its platform database role is made when the stack starts, and the
// password is kept on a volume only provisioning mounts rather than in an environment anyone with
// Docker access can print. Setting both is refused, and so is a file that cannot be read or is empty.
func platformDBURL() string {
	url, err := platformDBURLFrom(os.Getenv, os.ReadFile)
	if err != nil {
		log.Fatalf("%v", err)
	}
	return url
}

func platformDBURLFrom(getenv func(string) string, readFile func(string) ([]byte, error)) (string, error) {
	direct, file := getenv("PLATFORM_DB_URL"), getenv("PLATFORM_DB_URL_FILE")
	switch {
	case file == "":
		return direct, nil
	case direct != "":
		return "", errors.New("set PLATFORM_DB_URL or PLATFORM_DB_URL_FILE, not both")
	}
	raw, err := readFile(file)
	if err != nil {
		return "", fmt.Errorf("PLATFORM_DB_URL_FILE: %w", err)
	}
	url := strings.TrimSpace(string(raw))
	if url == "" {
		return "", errors.New("PLATFORM_DB_URL_FILE: the file is empty")
	}
	return url, nil
}
