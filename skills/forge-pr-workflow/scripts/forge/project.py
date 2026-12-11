"""GitHub Project items and their Status."""
from __future__ import annotations

from typing import Any

from .core import CONFIG, Repo, Stop, graphql

PROJECT_QUERY = """query($owner:String!,$name:String!){repository(owner:$owner,name:$name){projectsV2(first:10){nodes{
id title field(name:"Status"){... on ProjectV2SingleSelectField{id options{id name}}}}}}}"""
ADD_ITEM = """mutation($project:ID!,$content:ID!){addProjectV2ItemById(input:{projectId:$project,contentId:$content}){item{id}}}"""
ITEM_QUERY = """query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){issue(number:$number){
projectItems(first:50){nodes{id project{id} fieldValueByName(name:"Status"){... on ProjectV2ItemFieldSingleSelectValue{name}}}}}}}"""
SET_STATUS = """mutation($project:ID!,$item:ID!,$field:ID!,$option:String!){updateProjectV2ItemFieldValue(input:{
projectId:$project,itemId:$item,fieldId:$field,value:{singleSelectOptionId:$option}}){projectV2Item{id}}}"""


def linked_project(repo: Repo) -> dict[str, Any] | None:
    owner, name = repo.slug.split("/", 1)
    nodes = graphql(PROJECT_QUERY, owner=owner, name=name)["repository"]["projectsV2"]["nodes"]
    if repo.project:
        nodes = [n for n in nodes if n["title"] == repo.project]
    if len(nodes) > 1:
        raise Stop(f"{repo.slug} links several Projects; name one as `project` in {CONFIG}")
    return nodes[0] if nodes else None


def status_option(project: dict[str, Any], status: str) -> dict[str, str]:
    options = (project.get("field") or {}).get("options", [])
    option = next((o for o in options if o["name"].casefold() == status.casefold()), None)
    if not option:
        raise Stop(f"Project {project['title']!r} has no Status option {status!r} (available: "
                   f"{', '.join(o['name'] for o in options) or 'none'}); Status options are never created here")
    return option


def add_item(project: dict[str, Any], content_id: str) -> str:
    return graphql(ADD_ITEM, project=project["id"], content=content_id)["addProjectV2ItemById"]["item"]["id"]


def set_status(project: dict[str, Any], content_id: str, status: str) -> str:
    option = status_option(project, status)
    graphql(SET_STATUS, project=project["id"], item=add_item(project, content_id), field=project["field"]["id"],
            option=option["id"])
    return f"{project['title']}: {option['name']}"


def item_status(repo: Repo, project: dict[str, Any], number: int) -> tuple[bool, str | None]:
    """Whether issue N is an item of the Project, and its Status there."""
    owner, name = repo.slug.split("/", 1)
    nodes = graphql(ITEM_QUERY, owner=owner, name=name, number=number)["repository"]["issue"]["projectItems"]["nodes"]
    item = next((n for n in nodes if n["project"]["id"] == project["id"]), None)
    return item is not None, ((item or {}).get("fieldValueByName") or {}).get("name")
