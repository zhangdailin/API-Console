package doubao

import (
	"strings"

	"orchids-api/internal/store"
)

type Model = store.DoubaoModelRoute

var models = []Model{
	{ID: "doubao", Name: "Doubao", ModeID: "1", ModelItemKey: "0", AgentMode: 2, ConversationMode: "1", ReasoningEffort: 4},
	{ID: "doubao-think", Name: "Doubao Think", ModeID: "1", ModelItemKey: "0", AgentMode: 2, ConversationMode: "1", ReasoningEffort: 1, DeepThink: 1},
	{ID: "doubao-expert", Name: "Doubao Expert", ModeID: "1", ModelItemKey: "3", AgentMode: 2, ConversationMode: "1", ReasoningEffort: 4},
	{ID: "doubao-work", Name: "Doubao Work", ModeID: "3", ModelItemKey: "9", AgentMode: 1, ConversationMode: "2", ReasoningEffort: 4},
	{ID: "doubao-pro", Name: "Doubao Pro", ModeID: "3", ModelItemKey: "5", AgentMode: 1, ConversationMode: "2", ReasoningEffort: 4},
}

func Models() []Model { return append([]Model(nil), models...) }

func FindModel(id string) (Model, bool) {
	return findModel(models, id)
}

func findModel(available []Model, id string) (Model, bool) {
	id = strings.TrimSpace(id)
	for _, model := range available {
		if strings.EqualFold(model.ID, id) {
			return model, true
		}
	}
	return Model{}, false
}

func accountModelMenu(acc *store.Account) []Model {
	if acc != nil && acc.DoubaoCatalog != nil && acc.DoubaoCatalog.UserID == acc.UserID {
		return acc.DoubaoCatalog.Models
	}
	return nil
}

func findAccountModel(acc *store.Account, id string) (Model, bool) {
	if menu := accountModelMenu(acc); len(menu) > 0 {
		return findModel(menu, id)
	}
	return FindModel(id)
}
