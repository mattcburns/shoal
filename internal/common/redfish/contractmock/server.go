// SPDX-License-Identifier: AGPL-3.0-or-later

package contractmock

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Profile struct {
	VendorName         string
	FixtureDir         string
	RequireETagStatus  int
	RequireSessionAuth bool
	RejectBootDisabled bool
	DellOEMBoot        bool
	SystemScopedVM     bool
	Username           string
	Password           string
}

type StateSnapshot struct {
	PowerState       string
	OverrideEnabled  string
	OverrideTarget   string
	DellBootOnce     string
	DellBootDevice   string
	MediaInserted    bool
	MediaImage       string
	AccountPassword  string
	SessionCreated   int
	SessionDeleted   int
	ETagRejections   int
	TaskPolls        int
	ResetCount       int
	CriticalSELCount int
}

type Server struct {
	profile Profile

	mu             sync.Mutex
	serviceRoot    map[string]any
	system         map[string]any
	manager        map[string]any
	vm             map[string]any
	account        map[string]any
	selEntries     map[string]any
	systemID       string
	systemURI      string
	managerID      string
	managerURI     string
	vmCollURI      string
	vmURI          string
	accountURI     string
	selCollURI     string
	etagSeq        int
	resourceETags  map[string]string
	sessionToken   string
	sessionPath    string
	username       string
	password       string
	dellBootOnce   string
	dellBootDevice string
	sessionCreated int
	sessionDeleted int
	etagRejections int
	taskPolls      int
	taskExists     bool
	dellJobPolls   int
	resetCount     int
	critSELCount   int
}

func LoadFromDir(rootDir, vendor string, p Profile) (*Server, error) {
	if p.VendorName == "" {
		p.VendorName = vendor
	}
	if p.Username == "" {
		p.Username = "admin"
	}
	if p.Password == "" {
		p.Password = "initial-lab-pass"
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, fmt.Errorf("contractmock: open root %s: %w", rootDir, err)
	}
	defer func() { _ = root.Close() }()

	loadJSON := func(name string) (map[string]any, error) {
		rel := filepath.ToSlash(filepath.Join(vendor, name))
		b, rerr := root.ReadFile(rel)
		if rerr != nil {
			return nil, fmt.Errorf("contractmock: read %s: %w", rel, rerr)
		}
		var doc map[string]any
		if uerr := json.Unmarshal(b, &doc); uerr != nil {
			return nil, fmt.Errorf("contractmock: parse %s: %w", rel, uerr)
		}
		return doc, nil
	}

	sr, err := loadJSON("service_root.json")
	if err != nil {
		return nil, err
	}
	sys, err := loadJSON("system.json")
	if err != nil {
		return nil, err
	}
	mgr, err := loadJSON("manager.json")
	if err != nil {
		return nil, err
	}
	vm, err := loadJSON("virtual_media.json")
	if err != nil {
		return nil, err
	}
	acct, err := loadJSON("account.json")
	if err != nil {
		return nil, err
	}
	sel, err := loadJSON("sel_entries.json")
	if err != nil {
		return nil, err
	}

	sysID, _ := sys["Id"].(string)
	sysURI, _ := sys["@odata.id"].(string)
	mgrID, _ := mgr["Id"].(string)
	mgrURI, _ := mgr["@odata.id"].(string)
	vmURI, _ := vm["@odata.id"].(string)
	acctURI, _ := acct["@odata.id"].(string)
	selURI, _ := sel["@odata.id"].(string)

	vmCollURI := ""
	if idx := strings.LastIndexByte(vmURI, '/'); idx > 0 {
		vmCollURI = vmURI[:idx]
	}

	s := &Server{
		profile:       p,
		serviceRoot:   sr,
		system:        sys,
		manager:       mgr,
		vm:            vm,
		account:       acct,
		selEntries:    sel,
		systemID:      sysID,
		systemURI:     sysURI,
		managerID:     mgrID,
		managerURI:    mgrURI,
		vmCollURI:     vmCollURI,
		vmURI:         vmURI,
		accountURI:    acctURI,
		selCollURI:    selURI,
		resourceETags: make(map[string]string),
		username:      p.Username,
		password:      p.Password,
	}
	s.bumpETagLocked(sysURI)
	s.bumpETagLocked(acctURI)
	s.bumpETagLocked(mgrURI)
	return s, nil
}

func (s *Server) bumpETagLocked(uri string) string {
	s.etagSeq++
	tag := fmt.Sprintf(`"v%d"`, s.etagSeq)
	s.resourceETags[uri] = tag
	return tag
}

func (s *Server) InjectCriticalSEL(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.critSELCount++
	members, _ := s.selEntries["Members"].([]any)
	id := strconv.Itoa(len(members) + 1)
	members = append(members, map[string]any{
		"@odata.id": s.selCollURI + "/" + id,
		"Id":        id,
		"Severity":  "Critical",
		"Message":   msg,
		"Created":   time.Now().UTC().Format(time.RFC3339Nano),
	})
	s.selEntries["Members"] = members
	s.selEntries["Members@odata.count"] = len(members)
}

func (s *Server) Snapshot() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	boot, _ := s.system["Boot"].(map[string]any)
	power, _ := s.system["PowerState"].(string)
	oe, _ := boot["BootSourceOverrideEnabled"].(string)
	ot, _ := boot["BootSourceOverrideTarget"].(string)
	ins, _ := s.vm["Inserted"].(bool)
	img, _ := s.vm["Image"].(string)
	return StateSnapshot{
		PowerState:       power,
		OverrideEnabled:  oe,
		OverrideTarget:   ot,
		DellBootOnce:     s.dellBootOnce,
		DellBootDevice:   s.dellBootDevice,
		MediaInserted:    ins,
		MediaImage:       img,
		AccountPassword:  s.password,
		SessionCreated:   s.sessionCreated,
		SessionDeleted:   s.sessionDeleted,
		ETagRejections:   s.etagRejections,
		TaskPolls:        s.taskPolls,
		ResetCount:       s.resetCount,
		CriticalSELCount: s.critSELCount,
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimSuffix(r.URL.Path, "/")
	if p == "" {
		p = "/"
	}

	if p == "/redfish/v1" && r.Method == http.MethodGet {
		s.mu.Lock()
		sr := s.serviceRoot
		s.mu.Unlock()
		writeMockJSON(w, http.StatusOK, sr)
		return
	}
	if p == "/redfish/v1/SessionService/Sessions" && r.Method == http.MethodPost {
		s.handleCreateSession(w, r)
		return
	}
	if p == "/redfish/v1/SessionService/Sessions/1" && r.Method == http.MethodDelete {
		s.mu.Lock()
		s.sessionToken = ""
		s.sessionPath = ""
		s.sessionDeleted++
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if !s.authorize(r) {
		writeMockJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case p == "/redfish/v1" && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, s.serviceRoot)

	case p == "/redfish/v1/Systems" && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, collectionDoc("/redfish/v1/Systems", s.systemURI))

	case p == s.systemURI && r.Method == http.MethodGet:
		w.Header().Set("ETag", s.resourceETags[s.systemURI])
		writeMockJSON(w, http.StatusOK, s.system)

	case p == s.systemURI && r.Method == http.MethodPatch:
		s.handlePatchSystemLocked(w, r)

	case p == s.systemURI+"/Actions/ComputerSystem.Reset" && r.Method == http.MethodPost:
		s.handleResetLocked(w, r)

	case p == "/redfish/v1/Managers" && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, collectionDoc("/redfish/v1/Managers", s.managerURI))

	case p == s.managerURI && r.Method == http.MethodGet:
		w.Header().Set("ETag", s.resourceETags[s.managerURI])
		writeMockJSON(w, http.StatusOK, s.manager)

	case s.profile.DellOEMBoot && p == s.managerURI+"/Oem/Dell/DellAttributes/"+s.managerID && r.Method == http.MethodPatch:
		s.handleDellOEMBootLocked(w, r)

	case p == s.managerURI+"/LogServices" && r.Method == http.MethodGet:
		logURI := s.logServiceURI()
		writeMockJSON(w, http.StatusOK, collectionDoc(s.managerURI+"/LogServices", logURI))

	case p == s.logServiceURI() && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, map[string]any{
			"@odata.id": s.logServiceURI(),
			"Id":        "LogService",
			"Entries":   map[string]any{"@odata.id": s.selCollURI},
		})

	case p == s.selCollURI && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, s.selEntries)

	case strings.HasPrefix(p, s.selCollURI+"/") && r.Method == http.MethodGet:
		s.handleGetSELEntryLocked(w, p)

	case p == s.vmCollURI && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, collectionDoc(s.vmCollURI, s.vmURI))

	case p == s.vmURI && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, s.vm)

	case p == s.vmURI+"/Actions/VirtualMedia.InsertMedia" && r.Method == http.MethodPost:
		s.handleInsertMediaLocked(w, r)

	case p == s.vmURI+"/Actions/VirtualMedia.EjectMedia" && r.Method == http.MethodPost:
		s.vm["Inserted"] = false
		s.vm["Image"] = ""
		s.vm["ConnectedVia"] = "NotConnected"
		writeMockJSON(w, http.StatusNoContent, nil)

	case p == "/redfish/v1/AccountService" && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/AccountService",
			"Accounts":  map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts"},
		})

	case p == "/redfish/v1/AccountService/Accounts" && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, collectionDoc("/redfish/v1/AccountService/Accounts", s.accountURI))

	case p == s.accountURI && r.Method == http.MethodGet:
		w.Header().Set("ETag", s.resourceETags[s.accountURI])
		writeMockJSON(w, http.StatusOK, s.account)

	case p == s.accountURI && r.Method == http.MethodPatch:
		s.handlePatchAccountLocked(w, r)

	case p == "/redfish/v1/UpdateService" && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/UpdateService",
			"Actions": map[string]any{
				"#UpdateService.SimpleUpdate": map[string]any{
					"target": "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate",
				},
			},
		})

	case p == "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate" && r.Method == http.MethodPost:
		s.taskExists = true
		s.taskPolls = 0
		w.Header().Set("Location", "/redfish/v1/TaskService/Tasks/1")
		writeMockJSON(w, http.StatusAccepted, map[string]any{
			"@odata.id": "/redfish/v1/TaskService/Tasks/1",
			"Id":        "1",
			"TaskState": "Running",
		})

	case p == "/redfish/v1/TaskService" && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/TaskService",
			"Tasks":     map[string]any{"@odata.id": "/redfish/v1/TaskService/Tasks"},
		})

	case p == "/redfish/v1/TaskService/Tasks/1" && r.Method == http.MethodGet && s.taskExists:
		s.taskPolls++
		state := "Running"
		status := "OK"
		if s.taskPolls >= 2 {
			state = "Completed"
		}
		writeMockJSON(w, http.StatusOK, map[string]any{
			"@odata.id":  "/redfish/v1/TaskService/Tasks/1",
			"Id":         "1",
			"TaskState":  state,
			"TaskStatus": status,
		})

	case p == "/redfish/v1/Managers/iDRAC.Embedded.1/Oem/Dell/Jobs/JID_123456789" && r.Method == http.MethodGet:
		s.dellJobPolls++
		jobState := "Running"
		pct := 25
		if s.dellJobPolls >= 2 {
			jobState = "Completed"
			pct = 100
		}
		writeMockJSON(w, http.StatusOK, map[string]any{
			"@odata.id":       "/redfish/v1/Managers/iDRAC.Embedded.1/Oem/Dell/Jobs/JID_123456789",
			"Id":              "JID_123456789",
			"JobState":        jobState,
			"PercentComplete": pct,
		})

	case p == "/redfish/v1/Chassis" && r.Method == http.MethodGet:
		writeMockJSON(w, http.StatusOK, collectionDoc("/redfish/v1/Chassis"))

	default:
		writeMockJSON(w, http.StatusNotFound, map[string]any{"error": "not found: " + p})
	}
}

func (s *Server) logServiceURI() string {
	return strings.TrimSuffix(s.selCollURI, "/Entries")
}

func (s *Server) handleGetSELEntryLocked(w http.ResponseWriter, reqPath string) {
	members, _ := s.selEntries["Members"].([]any)
	for _, m := range members {
		entry, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := entry["@odata.id"].(string); id == reqPath {
			writeMockJSON(w, http.StatusOK, entry)
			return
		}
	}
	writeMockJSON(w, http.StatusNotFound, map[string]any{"error": "sel entry not found: " + reqPath})
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserName string `json:"UserName"`
		Password string `json:"Password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMockJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if body.UserName != s.username || body.Password != s.password {
		writeMockJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid credentials"})
		return
	}
	s.sessionCreated++
	s.sessionToken = fmt.Sprintf("tok-%s-%d", s.profile.VendorName, s.sessionCreated)
	s.sessionPath = "/redfish/v1/SessionService/Sessions/1"
	w.Header().Set("X-Auth-Token", s.sessionToken)
	w.Header().Set("Location", s.sessionPath)
	writeMockJSON(w, http.StatusCreated, map[string]any{
		"@odata.id": s.sessionPath,
		"Id":        "1",
		"UserName":  body.UserName,
	})
}

func (s *Server) authorize(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tok := r.Header.Get("X-Auth-Token"); tok != "" {
		return s.sessionToken != "" && tok == s.sessionToken
	}
	if s.profile.RequireSessionAuth {
		return false
	}
	u, p, ok := r.BasicAuth()
	if !ok {
		return false
	}
	return u == s.username && p == s.password
}

func (s *Server) checkETagLocked(w http.ResponseWriter, r *http.Request, uri string) bool {
	if s.profile.RequireETagStatus == 0 {
		return true
	}
	want := s.resourceETags[uri]
	got := strings.TrimSpace(r.Header.Get("If-Match"))
	if got == want || got == "*" {
		return true
	}
	s.etagRejections++
	w.Header().Set("ETag", want)
	writeMockJSON(w, s.profile.RequireETagStatus, map[string]any{"error": "etag required or mismatch"})
	return false
}

func (s *Server) handlePatchSystemLocked(w http.ResponseWriter, r *http.Request) {
	if !s.checkETagLocked(w, r, s.systemURI) {
		return
	}
	var patch map[string]any
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeMockJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if bootPatch, ok := patch["Boot"].(map[string]any); ok {
		if s.profile.RejectBootDisabled {
			if en, _ := bootPatch["BootSourceOverrideEnabled"].(string); en == "Disabled" {
				writeMockJSON(w, http.StatusBadRequest, map[string]any{"error": "Disabled boot override not supported"})
				return
			}
		}
		curBoot, _ := s.system["Boot"].(map[string]any)
		if curBoot == nil {
			curBoot = map[string]any{}
		}
		maps.Copy(curBoot, bootPatch)
		s.system["Boot"] = curBoot
	}
	w.Header().Set("ETag", s.bumpETagLocked(s.systemURI))
	writeMockJSON(w, http.StatusOK, s.system)
}

func (s *Server) handleDellOEMBootLocked(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Attributes map[string]string `json:"Attributes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMockJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if v, ok := body.Attributes["ServerBoot.1.BootOnce"]; ok {
		s.dellBootOnce = v
	}
	if v, ok := body.Attributes["ServerBoot.1.FirstBootDevice"]; ok {
		s.dellBootDevice = v
	}
	writeMockJSON(w, http.StatusOK, map[string]any{"Attributes": body.Attributes})
}

func (s *Server) handleResetLocked(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ResetType string `json:"ResetType"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMockJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	switch body.ResetType {
	case "On", "ForceRestart", "PowerCycle", "GracefulRestart":
		s.system["PowerState"] = "On"
	case "ForceOff", "GracefulShutdown":
		s.system["PowerState"] = "Off"
	default:
		writeMockJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported ResetType: " + body.ResetType})
		return
	}
	s.resetCount++
	writeMockJSON(w, http.StatusNoContent, nil)
}

func (s *Server) handleInsertMediaLocked(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Image    string `json:"Image"`
		Inserted *bool  `json:"Inserted"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMockJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	ins := true
	if body.Inserted != nil {
		ins = *body.Inserted
	}
	s.vm["Image"] = body.Image
	s.vm["Inserted"] = ins
	s.vm["ConnectedVia"] = "URI"
	writeMockJSON(w, http.StatusNoContent, nil)
}

func (s *Server) handlePatchAccountLocked(w http.ResponseWriter, r *http.Request) {
	if !s.checkETagLocked(w, r, s.accountURI) {
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMockJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if pw, ok := body["Password"].(string); ok && pw != "" {
		s.password = pw
	}
	w.Header().Set("ETag", s.bumpETagLocked(s.accountURI))
	writeMockJSON(w, http.StatusOK, s.account)
}

func collectionDoc(odataID string, memberURIs ...string) map[string]any {
	members := make([]map[string]any, 0, len(memberURIs))
	for _, u := range memberURIs {
		members = append(members, map[string]any{"@odata.id": u})
	}
	return map[string]any{
		"@odata.id":           odataID,
		"Members@odata.count": len(members),
		"Members":             members,
	}
}

func writeMockJSON(w http.ResponseWriter, status int, v any) {
	if status == http.StatusNoContent || v == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
