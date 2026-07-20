package main

import (
	"encoding/json"
	"log"
	"os/exec"
	"regexp"
	"strings"
)

var dockerExitCodeRe = regexp.MustCompile(`Exited \((\d+)\)`)
var unitNameRe = regexp.MustCompile(`^[a-zA-Z0-9:_.@-]+\.service$`)

// classifyContainerState normalizes Docker state to the same 3 categories
// that systemd services use: "active" | "failed" | "inactive".
// docker ps returns a field "State" (running, exited, dead, paused, restarting,
// created) and "Status" readable (i.e: "Exited (137) 2 minutes ago") from which
// we extract the exit code to know if it was a clean exit.
func classifyContainerState(state string, status string) string {
	switch state {
	case "running":
		return "active"
	case "dead":
		return "failed"
	case "exited":
		if m := dockerExitCodeRe.FindStringSubmatch(status); m != nil && m[1] != "0" {
			return "failed"
		}
		return "inactive"
	default:
		// paused, restarting, created, removing: they are not a clean "active"
		// nor a failure, we leave them grey for the moment.
		return "inactive"
	}
}

/*
	 classifyServiceState reduces de state "Active" of systemd (active, failed,
		 inactive, activating, deactivating, reloading...) to 3 states which paint
		 the LED: "active" | "failed" | "inactive".
*/
func classifyServiceState(active string) string {
	switch active {
	case "active":
		return "active"
	case "failed":
		return "failed"
	default:
		return "inactive"
	}
}

func updateListContainers() ([]Container, error) {
	// Same usage as updateListServices: fail here, with a clear message,
	// specially useful usually is not installed by default.
	path, err := exec.LookPath("docker")
	if err != nil {
		return nil, err
	}
	// -a: include stopped services
	cmd := exec.Command(path, "ps", "-a", "--format", "{{json .}}")
	out, err := cmd.Output()
	if err != nil {
		log.Println("updateListContainers: failed to execute docker ps:", err)
		return nil, err
	}

	// docker ps --format '{{json .}}' offers a JSON per container instead of
	// an array, so we need to split by line and parse one by one
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	containers := make([]Container, 0, len(lines))

	for _, line := range lines {
		if line == "" {
			continue
		}
		var raw dockerContainer
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			log.Println("updateListContainers: failed to parse a line:", err)
			continue
		}
		containers = append(containers, Container{
			Name:   raw.Names,
			Image:  raw.Image,
			Status: raw.Status,
			Ports:  raw.Ports,
			Led:    classifyContainerState(raw.State, raw.Status),
		})
	}

	return containers, nil
}
