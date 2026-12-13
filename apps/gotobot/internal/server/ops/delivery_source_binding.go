package ops

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// A delivery form uses the same People/Source Registry authority as the People
// page. The operation changes only the person binding; the rule is saved
// separately so the caller can report both outcomes without claiming a
// transaction across unrelated config stores.
type bindSourceToPersonRequest struct {
	Platform      AccountPlatform `json:"platform"`
	AccountID     string          `json:"account_id"`
	SourceID      string          `json:"source_id,omitempty"`
	PersonID      string          `json:"person_id,omitempty"`
	NewPersonID   string          `json:"new_person_id,omitempty"`
	NewPersonName string          `json:"new_person_name,omitempty"`
}

func (d *Dashboard) bindSourceToPersonAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	if d.sourcesTargets == nil {
		http.Error(w, "People settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	var request bindSourceToPersonRequest
	if err := decodeJSON(w, r, &request); err != nil {
		http.Error(w, "Invalid person binding", http.StatusBadRequest)
		return
	}
	request.Platform = AccountPlatform(strings.ToLower(strings.TrimSpace(string(request.Platform))))
	request.AccountID = strings.TrimSpace(request.AccountID)
	request.SourceID = strings.TrimSpace(request.SourceID)
	request.PersonID = strings.TrimSpace(request.PersonID)
	request.NewPersonID = strings.TrimSpace(request.NewPersonID)
	request.NewPersonName = strings.TrimSpace(request.NewPersonName)
	if !validSourcePlatform(string(request.Platform)) || request.AccountID == "" ||
		(request.PersonID == "") == (request.NewPersonID == "") ||
		(request.NewPersonID != "" && request.NewPersonName == "") {
		http.Error(w, "Choose a source and an existing or new person", http.StatusBadRequest)
		return
	}
	options, err := d.sourceOptions()
	if err != nil {
		http.Error(w, "Source options could not be read", http.StatusBadGateway)
		return
	}
	key := canonicalSourceOptionKey(request.Platform, request.AccountID)
	var source *SourceOption
	for i := range options {
		option := &options[i]
		if canonicalSourceOptionKey(option.Platform, option.AccountID) == key {
			if source != nil {
				http.Error(w, "Duplicate source identity; resolve it in People first", http.StatusConflict)
				return
			}
			source = option
		}
	}
	if source != nil && source.BindingConflict {
		http.Error(w, "Source has conflicting People owners; resolve it in People first", http.StatusConflict)
		return
	}
	if source == nil || (source.SourceID == "" && source.Legacy) {
		// A historical rule/person record alone does not prove the source
		// exists in the current runtime or registry.
		http.Error(w, "Source is not registered or configured", http.StatusConflict)
		return
	}
	if !source.Enabled || source.RegistryState == SourceStateDisabled || source.RegistryState == SourceStateArchived {
		http.Error(w, "Source is disabled or archived", http.StatusConflict)
		return
	}
	if request.SourceID != "" && request.SourceID != source.SourceID {
		http.Error(w, "Source identity changed; refresh and select it again", http.StatusConflict)
		return
	}
	ownerID := request.PersonID
	if ownerID == "" {
		ownerID = request.NewPersonID
	}
	if source.PersonID != "" && source.PersonID != ownerID {
		http.Error(w, fmt.Sprintf("Source already belongs to %s", source.PersonDisplayName), http.StatusConflict)
		return
	}
	person, changed, err := d.sourcesTargets.BindSourceToPerson(request.PersonID, request.NewPersonID, request.NewPersonName,
		PersonSourceBinding{SourceID: source.SourceID, Platform: string(source.Platform), AccountID: source.AccountID,
			Handle: firstNonEmpty(source.Handle, source.AccountID), DisplayName: firstNonEmpty(source.DisplayName, source.AccountID), Enabled: true})
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrSourceBindingConflict) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, struct {
		Person Person `json:"person"`
		Saved  bool   `json:"binding_saved"`
		Bound  bool   `json:"bound"`
	}{Person: person, Saved: changed, Bound: true}, http.StatusOK)
}
