Every `python_sandbox` call is a full turn: the whole conversation is sent to the model again, and whatever the script returns stays in it from then on. Ten scripts with one tool call each cost far more than one script with ten. So plan the step, then write one script that does all of it and returns the answer rather than the data.

## Plan before you write

1. List what you need to know to finish the step, and which tools give you each part.
2. Look up every schema you're missing in one `search` script.
3. Write one script that gathers everything, follows up on what it finds, and returns a conclusion. Put the decisions you can state in advance ("if a pod is restarting, get its deployment") in the code as `if` and `for`, instead of looking at a result and then deciding.

Start a new script only when you have to read something and use judgment to know what comes next, or to make a change once you've checked the facts behind it.

## Patterns

These use common tools as examples. Look up the schemas of the ones you have.

### Loop over many targets, and keep going on errors

A failure in one target shouldn't lose the rest, so catch it and report it with the results.

```python
restarting, errors = [], {}
for cluster in tools.plrl_clusters(max_health_score=80, limit=20):
    handle = cluster["handle"]
    try:
        pods = tools.list_k8s_resources(cluster=handle, version="v1", kind="Pod")["items"]
    except ValueError as e:
        errors[handle] = str(e)
        continue
    for pod in pods:
        statuses = (pod.get("status") or {}).get("containerStatuses") or []
        restarts = sum([s.get("restartCount") or 0 for s in statuses])
        if restarts > 5:
            meta = pod["metadata"]
            restarting.append({"cluster": handle, "namespace": meta["namespace"], "pod": meta["name"], "restarts": restarts})

restarting.sort(key=lambda r: r["restarts"], reverse=True)
{"count": len(restarting), "worst": restarting[:10], "errors": errors}
```

### Follow a lead to its cause

Chain calls by feeding one result into the next, and collect the evidence you'd otherwise ask for in later turns.

```python
def get(kind, name, version="v1", group=""):
    try:
        return tools.describe_k8s_resource(cluster="prod", group=group, version=version, kind=kind, namespace="web", name=name)
    except ValueError as e:
        return {"error": str(e)}

findings = []
for pod in tools.list_k8s_resources(cluster="prod", version="v1", kind="Pod", namespace="web")["items"]:
    status = pod.get("status") or {}
    if status.get("phase") == "Running":
        continue
    owners = pod["metadata"].get("ownerReferences") or []
    finding = {"pod": pod["metadata"]["name"], "phase": status.get("phase"), "conditions": [
        c.get("message") for c in status.get("conditions") or [] if c.get("status") == "False"
    ]}
    if owners and owners[0]["kind"] == "ReplicaSet":
        replicas = get("ReplicaSet", owners[0]["name"], group="apps")
        finding["deployment"] = [o["name"] for o in (replicas.get("metadata") or {}).get("ownerReferences") or []]
        finding["images"] = [c["image"] for c in ((((replicas.get("spec") or {}).get("template") or {}).get("spec") or {}).get("containers") or [])]
    findings.append(finding)
findings[:20]
```

### Read every page

```python
clusters, offset = [], 0
while True:
    page = tools.plrl_clusters(limit=100, offset=offset)
    clusters.extend(page)
    if len(page) < 100:
        break
    offset += 100

versions = {}
for c in clusters:
    version = c.get("current_version") or "unknown"
    versions[version] = versions.get(version, 0) + 1
{"total": len(clusters), "by_version": versions}
```

### Keep what you may need again

`/scratch` lasts for your whole run. Save raw data there when a follow-up question is likely, and a later script can answer it without fetching anything.

```python
import json
from pathlib import Path

pods = tools.list_k8s_resources(cluster="prod", version="v1", kind="Pod", namespace="web")["items"]
Path("/scratch/web-pods.json").write_text(json.dumps(pods))

phases = {}
for p in pods:
    phase = (p.get("status") or {}).get("phase") or "unknown"
    phases[phase] = phases.get(phase, 0) + 1
{"saved": "/scratch/web-pods.json", "pods": len(pods), "phases": phases}
```

## Return little, but enough

- Return counts, the top few items, and the specific fields behind your conclusion. Never return a raw tool response.
- Anticipate the next question. If you'd want the namespace, timestamp or error message after seeing a name, include it now.
- Say what you left out (`"count": 312, "worst": [...]`), so you don't need another call to find out.
- Return errors next to the results, so a partial failure doesn't need a second script to diagnose.

## Changes

Calls that change something take effect immediately, and aren't undone if the script fails later. Do all the reading and checking in one script, then make the changes in another, also together. Record each one as it's made, so a failure partway doesn't lead you to repeat those that worked.
