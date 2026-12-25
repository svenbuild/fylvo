package eventhub

import "errors"

type (
	Event struct {
		Type   EventType `json:"type"`
		FileID string    `json:"file_id"`
		From   string    `json:"from"`
		To     string    `json:"to"`
	}

	EventType string
)

const (
	EventTypeCreate = "create"
	EventTypeModify = "modify"
	EventTypeRename = "rename"
	EventTypeDelete = "delete"
)

var (
	// ErrEventHubClosed is returned when operations are attempted on a closed EventHub.
	ErrEventHubClosed = errors.New("event hub is closed")
)

// eventState tracks the accumulated state for each file
type eventState struct {
	baseType    EventType // The base event type (Create, Delete, or first event type)
	originalSrc string    // The path the clients know, for Create the current one
	currentDst  string    // Current destination path
}

// moveTo sets where a file is now that the clients have at originalSrc.
func (s *eventState) moveTo(dst string) {
	if dst == s.originalSrc {
		s.baseType, s.currentDst = EventTypeModify, ""
	} else {
		s.baseType, s.currentDst = EventTypeRename, dst
	}
}

/*
Modify + Modify → keep only the last Modify;
Create + Modify → fold into a single Create with final metadata/content.
Create + Rename(a→b) → Create at b.
Create + Delete → drop both (ephemeral object never needs to reach clients).
Modify + Delete → Delete (intermediate Modify is irrelevant to final state).
Modify + Rename(a→b) → Rename(a→b).
Rename(a→b) + Rename(b→c) → Rename(a→c).
Rename(a→b) + Modify → emit Rename(a→b) then a single Modify at b (or fold Modify into Create if the chain starts with Create).
Rename(a→b) + Delete → Delete at a, the clients do not know b.
Rename(a→b) + Rename(b→a) → Modify, there can have been one before or in between.
Delete + Create at the same path → Modify, e.g. restored from the trash bin. The clients still have the file.
Delete at a + Create at b → Rename(a→b).
*/
// DebounceEvents takes time-ordered events and returns debounced/merged events.
func DebounceEvents(in []*Event) []*Event {
	if len(in) == 0 {
		return nil
	}

	states := make(map[string]*eventState) // keyed by FileID
	order := make([]string, 0)             // to preserve order of first appearance

	for _, e := range in {
		state, exists := states[e.FileID]

		if !exists {
			// First event for this file
			order = append(order, e.FileID)
			states[e.FileID] = &eventState{
				baseType:    e.Type,
				originalSrc: e.From,
				currentDst:  e.To,
			}
			continue
		}

		switch e.Type {
		case EventTypeCreate:
			if state.baseType == EventTypeDelete {
				state.moveTo(e.From)
			}

		case EventTypeModify:
			// Create, Modify and Rename already make the clients take the file as it is now; after a Delete
			// there is nothing to modify.

		case EventTypeRename:
			switch state.baseType {
			case EventTypeCreate:
				// Create + Rename(a→b) → Create at b
				state.originalSrc = e.To
				state.currentDst = ""
			case EventTypeModify:
				// Modify + Rename → emit Rename only
				state.moveTo(e.To)
			case EventTypeRename:
				// Rename(a→b) + Rename(b→c) → Rename(a→c)
				state.moveTo(e.To)
			case EventTypeDelete:
				// Delete + Rename → should not happen, ignore
			}

		case EventTypeDelete:
			switch state.baseType {
			case EventTypeCreate:
				// Create + Delete → drop both (ephemeral object)
				delete(states, e.FileID)
				// Remove from order
				for i, id := range order {
					if id == e.FileID {
						order = append(order[:i], order[i+1:]...)
						break
					}
				}
			case EventTypeModify, EventTypeRename:
				// Modify + Delete, Rename + Delete → Delete at the path the clients know
				state.baseType = EventTypeDelete
				state.currentDst = ""
			case EventTypeDelete:
				// Delete + Delete → keep Delete (should not happen normally)
			}
		}
	}

	// Build output events in order
	result := make([]*Event, 0, len(order))
	for _, fileID := range order {
		state, exists := states[fileID]
		if !exists {
			continue
		}

		switch state.baseType {
		case EventTypeCreate:
			result = append(result, &Event{
				Type:   EventTypeCreate,
				FileID: fileID,
				From:   state.originalSrc,
			})
		case EventTypeModify:
			result = append(result, &Event{
				Type:   EventTypeModify,
				FileID: fileID,
				From:   state.originalSrc,
			})
		case EventTypeRename:
			result = append(result, &Event{
				Type:   EventTypeRename,
				FileID: fileID,
				From:   state.originalSrc,
				To:     state.currentDst,
			})
		case EventTypeDelete:
			result = append(result, &Event{
				Type:   EventTypeDelete,
				FileID: fileID,
				From:   state.originalSrc,
			})
		}
	}

	return result
}
