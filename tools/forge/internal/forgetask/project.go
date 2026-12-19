package forgetask

// GitHub Project items and their Status (the former Python's forge/project.py, removed by #307).

import (
	"strings"
)

const (
	projectQuery = `query($owner:String!,$name:String!){repository(owner:$owner,name:$name){projectsV2(first:10){nodes{
id title field(name:"Status"){... on ProjectV2SingleSelectField{id options{id name}}}}}}}`
	addItemQuery = `mutation($project:ID!,$content:ID!){addProjectV2ItemById(input:{projectId:$project,contentId:$content}){item{id}}}`
	itemQuery    = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){issue(number:$number){
projectItems(first:50){nodes{id project{id} fieldValueByName(name:"Status"){... on ProjectV2ItemFieldSingleSelectValue{name}}}}}}}`
	setStatusQuery = `mutation($project:ID!,$item:ID!,$field:ID!,$option:String!){updateProjectV2ItemFieldValue(input:{
projectId:$project,itemId:$item,fieldId:$field,value:{singleSelectOptionId:$option}}){projectV2Item{id}}}`
)

func splitSlug(slug string) (string, string) {
	owner, name, ok := strings.Cut(slug, "/")
	if !ok {
		raise("ValueError", "not enough values to unpack (expected 2, got 1)")
	}
	return owner, name
}

// linkedProject is the repository's Project (the configured one when it links several), nil when none.
func (a *app) linkedProject(repo *Repo) (any, error) {
	owner, name := splitSlug(repo.Slug)
	data, err := a.graphql(projectQuery, variable{"owner", owner}, variable{"name", name})
	if err != nil {
		return nil, err
	}
	nodes := list(items(data, "repository", "projectsV2", "nodes"))
	if repo.Project != "" {
		var named []any
		for _, node := range nodes {
			if pyEq(item(node, "title"), repo.Project) {
				named = append(named, node)
			}
		}
		nodes = named
	}
	if len(nodes) > 1 {
		return nil, stopf("%s links several Projects; name one as `project` in %s", repo.Slug, configPath)
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	return nodes[0], nil
}

func statusOption(project any, status string) (any, error) {
	field := get(project, "field")
	var options []any
	if truthy(field) {
		options = list(getOr(field, "options", []any{}))
	}
	for _, option := range options {
		if casefold(itemStr(option, "name")) == casefold(status) {
			return option, nil
		}
	}
	names := make([]string, len(options))
	for index, option := range options {
		names[index] = itemStr(option, "name")
	}
	available := strings.Join(names, ", ")
	if available == "" {
		available = "none"
	}
	return nil, stopf("Project %s has no Status option %s (available: %s); Status options are never created here",
		repr(item(project, "title")), repr(status), available)
}

func (a *app) addItem(project any, contentID string) (string, error) {
	data, err := a.graphql(addItemQuery, variable{"project", str(item(project, "id"))}, variable{"content", contentID})
	if err != nil {
		return "", err
	}
	return str(items(data, "addProjectV2ItemById", "item", "id")), nil
}

func (a *app) setStatus(project any, contentID, status string) (string, error) {
	option, err := statusOption(project, status)
	if err != nil {
		return "", err
	}
	itemID, err := a.addItem(project, contentID)
	if err != nil {
		return "", err
	}
	if _, err := a.graphql(setStatusQuery, variable{"project", str(item(project, "id"))}, variable{"item", itemID},
		variable{"field", str(items(project, "field", "id"))}, variable{"option", str(item(option, "id"))}); err != nil {
		return "", err
	}
	return str(item(project, "title")) + ": " + str(item(option, "name")), nil
}

// itemStatus is whether issue number is an item of the Project, and its Status there ("" for none).
func (a *app) itemStatus(repo *Repo, project any, number int) (bool, string, error) {
	owner, name := splitSlug(repo.Slug)
	data, err := a.graphql(itemQuery, variable{"owner", owner}, variable{"name", name}, variable{"number", number})
	if err != nil {
		return false, "", err
	}
	nodes := list(items(data, "repository", "issue", "projectItems", "nodes"))
	for _, node := range nodes {
		if pyEq(items(node, "project", "id"), item(project, "id")) {
			value := get(node, "fieldValueByName")
			if !truthy(value) {
				return true, "", nil
			}
			name := get(value, "name")
			if name == nil {
				return true, "", nil
			}
			return true, asStr(name), nil
		}
	}
	return false, "", nil
}
