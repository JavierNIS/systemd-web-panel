package main

import (
	"encoding/json"
	"os/exec"
	"strings"
	"log"
	"regexp"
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

/* classifyServiceState reduces de state "Active" of systemd (active, failed,
	 inactive, activating, deactivating, reloading...) to 3 states which paint 
	 the LED: "active" | "failed" | "inactive". */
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


/*
This helper function is meant to safely obtain three lists of services from systemd.
The first list is for active services, the second list is for inactive and failed services.
*/
func updateListServices() ([]Service, []Service, error) {
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return nil, nil, err
	}
	stateCmd := []string{"active", "inactive", "failed"}
	outputs := make([][]byte, len(stateCmd))

	numServices := 0
	for out,state := range(stateCmd){
		cmd := exec.Command(path, 
		"list-units", 
		"--type=service", 
		"--output=json",
		"--state="+state,
		)
		outputs[out], err = cmd.Output()
		if err != nil {
			log.Println("updateListServices: failed to execute systemctl:", err)
			//if there is an error we bail out immediately instead of showing
			//half the information or less
			return nil, nil, err
		}
	}

	raw := make([][]systemdService, len(outputs))
	for current,output := range(outputs){
		err = json.Unmarshal(output, &raw[current])
		if err != nil {
			return nil, nil, err
		}
		numServices += len(raw[current])
	}
	
	/*
	Currently in raw we have 3 json for each state we are currently interested in,
	in the future, we should look for a better way to handling obtaining al systemd
	services, but this should work, as the trasition states aren't taken into account
	by the three state model we currently have setup. Anyway, the raw[0] should contain
	the active services, and raw[1]+raw[2] the inactive and failed services. 
	So we will operate accordingly
	*/
	services := make([]Service, 0, numServices)

	for _, listSystemd := range raw {
		for _,s := range listSystemd {
			service := Service{
				Name: s.Unit,
				Load: s.Load,
				Active: s.Active,
				Sub: s.Sub,
				Desc: s.Description,
				Led: classifyServiceState(s.Active),
			}
			services = append(services, service)
		}
	}
	//recover the services according to their state
	return services[0:len(raw[0])], services[len(raw[0]):], nil
}

/*
isValidUnitName guards against passing anything other than a plain
"name.service" unit into systemctl's argv. exec.Command never goes through
a shell, so classic shell injection (";", "&&", backticks...) isn't
possible here - but a crafted name like "--now" would still be read by
systemctl as a flag rather than a unit name. Validating the shape closes
that gap before the value ever reaches exec.Command.
*/
func isValidUnitName(name string) bool {
	return unitNameRe.MatchString(name)
}

var actionPastTense = map[string]string{
	"start":  "started",
	"stop":   "stopped",
	"reload": "reloaded",
}

/*
runSystemctl executes `systemctl <action> <name>` and turns the outcome into
a short, user-facing ActionResult. It deliberately never returns a Go
error: every case (bad name, missing binary, command failure) becomes a
result the caller can render as a fragment, success or not.
*/
func runSystemctl(action string, name string) ActionResult {
	if !isValidUnitName(name) {
		return ActionResult{Success: false, Message: "Invalid service name: " + name}
	}

	path, err := exec.LookPath("systemctl")
	if err != nil {
		return ActionResult{Success: false, Message: "systemctl was not found on this host."}
	}

	cmd := exec.Command(path, action, name)
	out, err := cmd.CombinedOutput()
	if err != nil {
		log.Println("runSystemctl:", action, name, err, string(out))
		return ActionResult{Success: false, Message: "Failed to " + action + " " + name + "."}
	}

	return ActionResult{Success: true, Message: "Service " + name + " " + actionPastTense[action] + "."}
}
