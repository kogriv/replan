import base64
from dataclasses import dataclass
import json
import os
import re
import socket
import time
import urllib.error
import urllib.parse
import urllib.request

from helper_envelope import OpenProjectWriteGuard
from platform_compat import normalize_windows_path


TRANSIENT_HTTP_STATUSES = {408, 429, 500, 502, 503, 504}

PERIMETER_KEY_ENV = "REPLAN_OPENPROJECT_PERIMETER_KEY"
PERIMETER_KEY_FILE_ENV = "REPLAN_OPENPROJECT_PERIMETER_KEY_FILE"
TOKEN_FILE_ENV = "REPLAN_OPENPROJECT_TOKEN_FILE"
PERIMETER_HEADER_ENV = "REPLAN_OPENPROJECT_PERIMETER_HEADER"
TIMEOUT_ENV = "REPLAN_OPENPROJECT_TIMEOUT_SECONDS"
RETRIES_ENV = "REPLAN_OPENPROJECT_RETRIES"
RETRY_DELAY_ENV = "REPLAN_OPENPROJECT_RETRY_DELAY_SECONDS"
DEFAULT_PERIMETER_HEADER = "X-Perimeter-Key"
ENV_FILE_ENV = "REPLAN_ENV_FILE"
ENVIRONMENT_ONLY_SETTINGS_FILE = "environment-only-settings.list"
INTERNAL_ENVIRONMENT_ONLY_FILE_SETTINGS = "REPLAN_INTERNAL_ENVIRONMENT_ONLY_FILE_SETTINGS"


def normalize_openproject_text(value):
    """Normalize line endings and insignificant trailing text whitespace."""
    return ("" if value is None else str(value)).replace("\r\n", "\n").rstrip()


DURATION_RE = re.compile(
    r"^PT(?:(?P<hours>\d+(?:\.\d+)?)H)?"
    r"(?:(?P<minutes>\d+(?:\.\d+)?)M)?"
    r"(?:(?P<seconds>\d+(?:\.\d+)?)S)?$"
)


def openproject_duration_seconds(value):
    if value in (None, ""):
        return None
    match = DURATION_RE.fullmatch(str(value))
    if not match or not any(match.groupdict().values()):
        return False
    return sum((
        float(match.group("hours") or 0) * 3600,
        float(match.group("minutes") or 0) * 60,
        float(match.group("seconds") or 0),
    ))


def openproject_durations_equal(actual, expected):
    actual_seconds = openproject_duration_seconds(actual)
    expected_seconds = openproject_duration_seconds(expected)
    if actual_seconds is None or expected_seconds is None:
        return actual_seconds is None and expected_seconds is None
    if actual_seconds is False or expected_seconds is False:
        return actual == expected
    return abs(actual_seconds - expected_seconds) <= 1


RESOURCE_ID = re.compile(r"[1-9][0-9]*")


def positive_resource_id(value):
    if type(value) not in (int, str) or not RESOURCE_ID.fullmatch(str(value)):
        raise OpenProjectWriteGuard("Missing or invalid OpenProject resource id.")
    return str(value)


def check_self(resource, collection, expected):
    links = resource.get("_links", {})
    if not isinstance(links, dict):
        raise OpenProjectWriteGuard("Invalid OpenProject resource links")
    if "self" in links and (not isinstance(links["self"], dict)
                            or links["self"].get("href") != f"/api/v3/{collection}/{expected}"):
        raise OpenProjectWriteGuard(f"Conflicting {collection} self link.")


def write_project(client, configured):
    """Resolve the configured project once per operation, independently of the WP."""
    if configured.isdigit():
        if not RESOURCE_ID.fullmatch(configured):
            raise ValueError("Invalid OpenProject project number")
        return configured, None
    if not configured or configured.strip() != configured:
        raise ValueError("Missing or invalid OpenProject project identifier")
    _, project = client.request_json(
        "GET", "/api/v3/projects/" + urllib.parse.quote(configured, safe=""), expected=(200,),
    )
    if not isinstance(project, dict):
        raise OpenProjectWriteGuard("Invalid OpenProject project lookup")
    number = positive_resource_id(project.get("id"))
    if project.get("identifier") != configured or project.get("_type", "Project") != "Project":
        raise OpenProjectWriteGuard("OpenProject project lookup mismatch.")
    check_self(project, "projects", number)
    return number, configured


def check_work_package(wp, wp_id, project, *, after=None):
    number, identifier = project
    if (not isinstance(wp, dict) or positive_resource_id(wp.get("id")) != positive_resource_id(wp_id)
            or wp.get("_type", "WorkPackage") != "WorkPackage"):
        raise OpenProjectWriteGuard("Unexpected OpenProject work package.")
    check_self(wp, "work_packages", wp_id)
    links = wp.get("_links", {})
    embedded = wp.get("_embedded", {})
    if not isinstance(embedded, dict):
        raise OpenProjectWriteGuard("Invalid embedded work package resources")
    owners = []
    if "project" in links:
        link = links["project"]
        if (not isinstance(link, dict) or link.get("href") != f"/api/v3/projects/{number}"
                or (identifier and link.get("identifier", identifier) != identifier)):
            raise OpenProjectWriteGuard(f"Work package {wp_id} project link mismatch.")
        owners.append(link.get("id", number))
    for container in (embedded, wp):
        if "project" in container:
            owner = container["project"]
            if not isinstance(owner, dict) or owner.get("_type", "Project") != "Project":
                raise OpenProjectWriteGuard("Invalid work package project")
            owners.append(owner.get("id"))
            check_self(owner, "projects", number)
            if identifier and owner.get("identifier", identifier) != identifier:
                raise OpenProjectWriteGuard("Conflicting work package project identifier.")
    for key in ("projectId", "project_id"):
        if key in wp:
            owners.append(wp[key])
    if not owners or any(positive_resource_id(owner) != number for owner in owners):
        raise OpenProjectWriteGuard(f"Missing or conflicting project for work package {wp_id}.")
    lock = wp.get("lockVersion")
    if type(lock) is not int or lock < 0 or (after is not None and lock <= after):
        raise OpenProjectWriteGuard(f"Invalid lockVersion for work package {wp_id}.")
    return lock


def check_dates(wp):
    for key in ("startDate", "dueDate"):
        if key not in wp or (wp[key] is not None and not isinstance(wp[key], str)):
            raise OpenProjectWriteGuard(f"Missing or invalid work package {key}.")


def write_status_catalog(client):
    out = []
    _, first_page = client.request_json("GET", "/api/v3/statuses", expected=(200,))
    items = list((first_page.get("_embedded") or {}).get("elements") or [])
    total = int(first_page.get("total") or len(items))
    page_size = int(first_page.get("pageSize") or len(items) or 100)
    offset = int(first_page.get("offset") or 1)
    while len(items) < total:
        offset += 1
        _, page = client.request_json(
            "GET", f"/api/v3/statuses?pageSize={page_size}&offset={offset}",
            expected=(200,),
        )
        batch = (page.get("_embedded") or {}).get("elements") or []
        if not batch:
            break
        items.extend(batch)
    for item in items:
        name = item.get("name") or item.get("_links", {}).get("self", {}).get("title")
        href = item.get("_links", {}).get("self", {}).get("href")
        if "id" in item and href != "/api/v3/statuses/" + positive_resource_id(item["id"]):
            raise OpenProjectWriteGuard("Conflicting status id and href")
        out.append((name, href))
    if len(items) != total:
        raise OpenProjectWriteGuard("Incomplete status catalog")
    return status_index(out)


def status_index(items):
    result = {}
    seen = set()
    for name, href in items:
        if (not name or name in result or href in seen
                or not re.fullmatch(r"/api/v3/statuses/[1-9][0-9]*", href or "")):
            raise OpenProjectWriteGuard("Invalid or ambiguous OpenProject status catalog")
        result[name] = href
        seen.add(href)
    return result


def check_status(wp, name, catalog):
    status = (wp.get("_links") or {}).get("status") or {}
    if (not isinstance(status, dict) or not name or not catalog.get(name)
            or status.get("title") != name or status.get("href") != catalog[name]):
        raise OpenProjectWriteGuard("Work package status differs from expected status.")


def unconfirmed_patch(wp_id, reason):
    return RuntimeError(json.dumps({
        "code": "openproject_unexpected_status", "method": "PATCH",
        "path": f"/api/v3/work_packages/{wp_id}", "outcome_unknown": True,
        "message": f"Unconfirmed work package {wp_id} update ({reason}). Inspect and re-preview.",
    }))


def patch_checked_work_package(client, wp_id, project, lock, payload):
    """Send only the caller's checked lock and authenticate the returned resource."""
    body = {**payload, "lockVersion": lock}
    try:
        _, updated = client.request_json("PATCH", f"/api/v3/work_packages/{wp_id}", body, expected=(200,))
        check_work_package(updated, wp_id, project, after=lock)
    except (ValueError, KeyError, TypeError, AttributeError) as exc:
        raise unconfirmed_patch(wp_id, exc) from exc
    return updated


def work_package_payload_mismatches(resource, payload):
    """Return fields a successful work-package response did not preserve."""
    mismatches = []
    for field, expected in payload.items():
        if field == "_links":
            actual_links = resource.get("_links") or {}
            for link_name, expected_link in expected.items():
                actual_href = (actual_links.get(link_name) or {}).get("href")
                if actual_href != expected_link.get("href"):
                    mismatches.append(f"_links.{link_name}")
        elif field == "description":
            if normalize_openproject_text(
                (resource.get("description") or {}).get("raw")
            ) != normalize_openproject_text(expected.get("raw")):
                mismatches.append(field)
        elif field == "estimatedTime":
            if not openproject_durations_equal(resource.get(field), expected):
                mismatches.append(field)
        elif field in {"startDate", "dueDate"}:
            if resource.get(field) != expected:
                mismatches.append(field)
        elif field in {"scheduleManually", "ignoreNonWorkingDays"}:
            if bool(resource.get(field)) != bool(expected):
                mismatches.append(field)
        elif resource.get(field) != expected:
            mismatches.append(field)
    return mismatches


class ConflictingSettingsError(ValueError):
    """Two names for one setting were supplied with different values."""


class MissingSettingError(ValueError):
    """A setting named a secret file that could not be read."""

    def __init__(self, setting):
        self.setting = setting
        super().__init__(f"required setting could not be read: {setting}")


class MixedProjectSettingsError(ValueError):
    """A settings file supplied per-project values for another project."""

    def __init__(self, settings):
        self.settings = tuple(settings)
        names = " ".join(self.settings)
        super().__init__(
            "environment project id conflicts with per-project settings "
            f"from the settings file: {names}"
        )


def mixed_project_settings(environ, used_settings):
    """Return used per-project names loaded from a conflicting settings file."""
    env_project = environ.get("REPLAN_INTERNAL_ENV_PROJECT_ID", "")
    file_project = environ.get("REPLAN_INTERNAL_FILE_PROJECT_ID", "")
    if not env_project or not file_project or env_project == file_project:
        return ()
    loaded = environ.get("REPLAN_INTERNAL_FILE_SETTINGS", ":")
    return tuple(name for name in used_settings if f":{name}:" in loaded)


def refuse_mixed_project_settings(environ, used_settings):
    names = mixed_project_settings(environ, used_settings)
    if names:
        raise MixedProjectSettingsError(names)


def _explicit_settings_environ(environ):
    """Load REPLAN_ENV_FILE for direct Python callers; shell wrappers mark it loaded."""
    if ENV_FILE_ENV not in environ or "REPLAN_INTERNAL_FILE_SETTINGS" in environ:
        return environ
    path = normalize_windows_path(environ.get(ENV_FILE_ENV, ""))
    try:
        lib_dir = os.path.dirname(__file__)
        with open(os.path.join(lib_dir, "settings.list"), encoding="utf-8") as stream:
            allowed = {
                line.strip() for line in stream
                if line.strip() and not line.lstrip().startswith("#")
            }
        with open(os.path.join(lib_dir, ENVIRONMENT_ONLY_SETTINGS_FILE), encoding="utf-8") as stream:
            environment_only = {
                line.strip() for line in stream
                if line.strip() and not line.lstrip().startswith("#")
            }
        with open(path, encoding="utf-8") as stream:
            lines = stream.readlines()
    except (OSError, UnicodeError) as exc:
        raise MissingSettingError(ENV_FILE_ENV) from exc

    loaded = dict(environ)
    env_project = environ.get("REPLAN_OPENPROJECT_PROJECT_ID", "")
    file_project = ""
    loaded_names = []
    environment_only_names = []
    for raw_line in lines:
        line = raw_line.rstrip("\r\n")
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export "):]
        if "=" not in line:
            continue
        key, value = line.split("=", 1)
        if not key or not key.replace("_", "a").isalnum():
            continue
        if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
            value = value[1:-1]
        if not value:
            continue
        if key in environment_only:
            environment_only_names.append(key)
            continue
        if key not in allowed:
            continue
        if key == "REPLAN_OPENPROJECT_PROJECT_ID" and not file_project:
            file_project = value
        if key in environ:
            continue
        loaded[key] = value
        loaded_names.append(key)
    loaded["REPLAN_INTERNAL_ENV_PROJECT_ID"] = env_project
    loaded["REPLAN_INTERNAL_FILE_PROJECT_ID"] = file_project
    loaded["REPLAN_INTERNAL_FILE_SETTINGS"] = ":" + ":".join(loaded_names) + ":"
    basename = os.path.basename(path)
    loaded[INTERNAL_ENVIRONMENT_ONLY_FILE_SETTINGS] = "".join(
        f"{basename}\t{name}\n" for name in environment_only_names
    )
    return loaded


def environment_only_setting_warnings(environ):
    """Describe ignored environment-only names without exposing their values."""
    by_file = {}
    facts = environ.get(INTERNAL_ENVIRONMENT_ONLY_FILE_SETTINGS, "")
    for line in facts.splitlines():
        basename, separator, name = line.partition("\t")
        if not separator or not basename or not name:
            continue
        by_file.setdefault(basename, set()).add(name)
    warnings = []
    for basename in sorted(by_file):
        names = sorted(by_file[basename])
        warnings.append({
            "code": "environment_only_setting_in_file",
            "message": (
                f"settings file {basename} contains environment-only settings "
                f"that were ignored: {', '.join(names)}"
            ),
            "severity": "warning",
            "target": {"kind": "settings_file", "id": basename},
            "file": basename,
            "settings": names,
        })
    return tuple(warnings)


def _secret_setting(environ, value_name, file_name):
    """Resolve a secret without ever including its value or file path in errors."""
    value = environ.get(value_name, "")
    if value:
        return value
    path = normalize_windows_path(environ.get(file_name, ""))
    if not path:
        return ""
    try:
        with open(path, encoding="utf-8") as stream:
            return stream.read().strip()
    except (OSError, UnicodeError) as exc:
        raise MissingSettingError(file_name) from exc


def _renamed_setting(environ, new_name, old_name):
    new_value = environ.get(new_name, "")
    old_value = environ.get(old_name, "")
    if new_value and old_value and new_value != old_value:
        raise ConflictingSettingsError(
            f"{new_name} and deprecated {old_name} must not have different values"
        )
    warnings = ()
    if old_value:
        warnings = ({
            "code": "deprecated_setting",
            "message": f"{old_name} is deprecated; use {new_name}",
            "severity": "warning",
            "target": {"kind": "env", "id": old_name},
            "replacement": new_name,
        },)
    return new_value or old_value, warnings


@dataclass(frozen=True)
class Settings:
    """Shared OpenProject settings read from the process environment.

    ``token_env`` may override REPLAN_OPENPROJECT_TOKEN_ENV; both default to
    OPENPROJECT_TOKEN. REPLAN_APPLY, REPLAN_ACTOR, REPLAN_KEEP_TEMP,
    REPLAN_OPENPROJECT_PROFILE, REPLAN_OPENPROJECT_FROM_FILE,
    REPLAN_OPENPROJECT_STATUS_SCOPE and REPLAN_OPENPROJECT_STATUS_PATH are
    process-environment-only settings and are deliberately absent from the
    dotenv allowlist in settings.list.
    """

    base_url: str = ""
    token_env: str = "OPENPROJECT_TOKEN"
    token: str = ""
    project_id: str = ""
    host_header: str = ""
    forwarded_proto: str = ""
    status_scope: str = "ready_only"
    status_path: str = "direct"
    assignee_user_id: str = ""
    assignee_name: str = ""
    target_project_id: str = ""
    target_project_name: str = ""
    profile: str = "openproject.demo"
    from_file: str = ""
    bindings_path: str = ""
    apply: str = ""
    keep_temp: str = ""
    project_path: str = ""
    perimeter_key: str = ""
    perimeter_header: str = DEFAULT_PERIMETER_HEADER
    timeout_seconds: float = 60.0
    retries: int = 0
    retry_delay_seconds: float = 2.0
    warnings: tuple = ()

    @classmethod
    def from_env(
        cls, token_env=None, *, require_token=False, environ=None,
        root_dir=None,
    ):
        process_environ = environ is None
        environ = os.environ if process_environ else environ
        environ = _explicit_settings_environ(environ)
        token_env = token_env or environ.get("REPLAN_OPENPROJECT_TOKEN_ENV", "") or "OPENPROJECT_TOKEN"
        token = _secret_setting(environ, token_env, TOKEN_FILE_ENV)
        if require_token and not token:
            raise MissingSettingError(token_env)
        project_id, id_warnings = _renamed_setting(
            environ,
            "REPLAN_OPENPROJECT_PROJECT_ID",
            "REPLAN_OPENPROJECT_TARGET_PROJECT_ID",
        )
        project_name, name_warnings = _renamed_setting(
            environ,
            "REPLAN_OPENPROJECT_PROJECT_NAME",
            "REPLAN_OPENPROJECT_TARGET_PROJECT_NAME",
        )
        project_name = project_name or project_id
        root_dir = normalize_windows_path(root_dir)
        bindings_path = normalize_windows_path(environ.get("REPLAN_OPENPROJECT_BINDINGS_PATH", ""))
        if not bindings_path and root_dir is not None:
            bindings_path = os.path.join(
                root_dir, "private", "openproject", f"{project_id}-bindings.yaml"
            )
        warnings = id_warnings + name_warnings + environment_only_setting_warnings(environ)
        if process_environ:
            os.environ["REPLAN_SETTING_WARNINGS_JSON"] = json.dumps(warnings)
        return cls(
            base_url=environ.get("REPLAN_OPENPROJECT_BASE_URL", ""),
            token_env=token_env,
            token=token,
            project_id=project_id,
            host_header=environ.get("REPLAN_OPENPROJECT_HOST_HEADER", ""),
            forwarded_proto=environ.get("REPLAN_OPENPROJECT_FORWARDED_PROTO", ""),
            status_scope=environ.get("REPLAN_OPENPROJECT_STATUS_SCOPE", "") or "ready_only",
            status_path=environ.get("REPLAN_OPENPROJECT_STATUS_PATH", "") or "direct",
            assignee_user_id=environ.get("REPLAN_OPENPROJECT_ASSIGNEE_USER_ID", ""),
            assignee_name=environ.get("REPLAN_OPENPROJECT_ASSIGNEE_NAME", ""),
            target_project_id=project_id,
            target_project_name=project_name,
            profile=environ.get("REPLAN_OPENPROJECT_PROFILE", "") or "openproject.demo",
            from_file=normalize_windows_path(environ.get("REPLAN_OPENPROJECT_FROM_FILE", "")),
            bindings_path=bindings_path,
            apply=environ.get("REPLAN_APPLY", ""),
            keep_temp=environ.get("REPLAN_KEEP_TEMP", ""),
            project_path=normalize_windows_path(environ.get("REPLAN_PROJECT", "")),
            perimeter_key=_secret_setting(
                environ, PERIMETER_KEY_ENV, PERIMETER_KEY_FILE_ENV
            ),
            perimeter_header=environ.get(PERIMETER_HEADER_ENV, "") or DEFAULT_PERIMETER_HEADER,
            timeout_seconds=_float_setting(environ, TIMEOUT_ENV, 60.0),
            retries=_int_setting(environ, RETRIES_ENV, 0),
            retry_delay_seconds=_float_setting(environ, RETRY_DELAY_ENV, 2.0),
            warnings=warnings,
        )

    def request_options(self):
        return {
            "timeout_seconds": self.timeout_seconds,
            "retries": self.retries,
            "retry_delay_seconds": self.retry_delay_seconds,
        }

    def request_metadata(self):
        return self.request_options()


class OpenProjectClient:
    def __init__(
        self,
        base_url,
        settings,
        host_header="",
        forwarded_proto="",
        *,
        default_expected=(200, 201, 204),
        missing_base_url_message=None,
        missing_token_message=None,
    ):
        self.base_url = base_url.rstrip("/")
        self.settings = settings
        self.host_header = host_header
        self.forwarded_proto = forwarded_proto
        self.default_expected = default_expected
        self.missing_base_url_message = missing_base_url_message
        self.missing_token_message = missing_token_message

    def headers(self, content_type="application/json"):
        return openproject_auth_headers(
            self.settings.token,
            self.host_header,
            self.forwarded_proto,
            content_type,
            perimeter_key=self.settings.perimeter_key,
            perimeter_header=self.settings.perimeter_header,
        )

    def request_json(self, method, path, payload=None, expected=None, *, idempotent=False):
        if not self.base_url and self.missing_base_url_message:
            raise RuntimeError(self.missing_base_url_message)
        if not self.settings.token and self.missing_token_message:
            raise RuntimeError(self.missing_token_message)
        data = json.dumps(payload).encode() if payload is not None else None
        req = urllib.request.Request(
            self.base_url + path,
            data=data,
            method=method,
            headers=self.headers(),
        )
        return openproject_request_json(
            req,
            method,
            path,
            self.default_expected if expected is None else expected,
            options=self.settings.request_options(),
            idempotent=idempotent,
        )

    def paginate(self, path, page_size, params=None, *, expected=(200,)):
        base_params = dict(params or {})

        def fetch_page(offset, requested_page_size):
            query = dict(base_params)
            query.update({"pageSize": str(requested_page_size), "offset": str(offset)})
            separator = "&" if "?" in path else "?"
            page_path = path + separator + urllib.parse.urlencode(query)
            _, data = self.request_json("GET", page_path, expected=expected)
            return data

        return openproject_collect_pages(fetch_page, page_size)


def _float_setting(environ, name, default):
    raw = environ.get(name, "")
    if raw == "":
        return default
    try:
        value = float(raw)
    except ValueError as exc:
        raise ValueError(f"{name} must be numeric") from exc
    if value <= 0:
        raise ValueError(f"{name} must be positive")
    return value


def _int_setting(environ, name, default):
    raw = environ.get(name, "")
    if raw == "":
        return default
    try:
        value = int(raw)
    except ValueError as exc:
        raise ValueError(f"{name} must be an integer") from exc
    if value < 0:
        raise ValueError(f"{name} must be non-negative")
    return value


def openproject_request_options():
    return Settings.from_env().request_options()


def openproject_request_metadata():
    options = openproject_request_options()
    return {
        "timeout_seconds": options["timeout_seconds"],
        "retries": options["retries"],
        "retry_delay_seconds": options["retry_delay_seconds"],
    }


def openproject_auth_headers(
    token,
    host_header="",
    forwarded_proto="",
    content_type="application/json",
    *,
    perimeter_key=None,
    perimeter_header=None,
):
    """Headers for an OpenProject API v3 request authenticated by API token.

    The single place that builds the Authorization header (GAP-018).
    """
    raw = f"apikey:{token}".encode()
    headers = {
        "Authorization": "Basic " + base64.b64encode(raw).decode(),
        "Accept": "application/json",
    }
    if content_type:
        headers["Content-Type"] = content_type
    if host_header:
        headers["Host"] = host_header
    if forwarded_proto:
        headers["X-Forwarded-Proto"] = forwarded_proto
    headers.update(openproject_perimeter_headers(perimeter_key, perimeter_header))
    return headers


def openproject_perimeter_headers(key=None, header=None):
    """The header a reverse proxy in front of OpenProject may ask of API clients.

    Some installations keep a shared password on every path and let an API
    client through only with a key in a request header, after which the
    client's own Authorization reaches OpenProject. The key is a secret: it
    comes from the environment and is never printed.
    """
    if key is None:
        key = os.environ.get(PERIMETER_KEY_ENV, "")
    if not key:
        return {}
    if header is None:
        header = os.environ.get(PERIMETER_HEADER_ENV, "")
    return {header or DEFAULT_PERIMETER_HEADER: key}


def summarize_error_body(body):
    """Reduce an HTTP error body to what an operator needs.

    Raw bodies are never echoed: they can carry private work-package titles,
    descriptions or field values into operator JSON and logs (GAP-018).
    OpenProject error documents keep their identifier and messages only.
    """
    if not body:
        return {}
    try:
        data = json.loads(body)
    except Exception:
        return {"raw_omitted": True, "raw_length": len(body)}
    if not isinstance(data, dict):
        return {"raw_omitted": True, "raw_length": len(body)}
    summary = {}
    for key in ("errorIdentifier", "message"):
        if data.get(key):
            summary[key] = data[key]
    details = []
    for item in ((data.get("_embedded") or {}).get("errors") or []):
        if isinstance(item, dict):
            details.append({k: item[k] for k in ("errorIdentifier", "message") if item.get(k)})
    if details:
        summary["errors"] = details
    if not summary:
        summary = {"raw_omitted": True, "raw_length": len(body)}
    return summary


def _parse_error_body(exc):
    return summarize_error_body(exc.read().decode(errors="replace"))


def _runtime_error(code, method, path, attempts, timeout_seconds, message, *, status=None, response=None, extra=None):
    payload = {
        "code": code,
        "method": method,
        "path": path,
        "attempts": attempts,
        "timeout_seconds": timeout_seconds,
        "message": message,
    }
    if status is not None:
        payload["status"] = status
    if response is not None:
        payload["response"] = response
    if extra:
        payload.update(extra)
    return RuntimeError(json.dumps(payload, ensure_ascii=False))


def _request_retry_policy(req, method, idempotent):
    if idempotent:
        return True, ""
    method = method.upper()
    if method in {"GET", "HEAD"}:
        return True, ""
    if method == "PATCH":
        try:
            payload = json.loads(req.data) if req.data is not None else None
        except (TypeError, ValueError, UnicodeDecodeError):
            payload = None
        if isinstance(payload, dict) and "lockVersion" in payload:
            return True, ""
        return False, "missing_lock_version"
    return False, "non_idempotent_method"


def _unknown_outcome(attempt, retry_skipped=""):
    outcome = {
        "retried": attempt > 0,
        "outcome_unknown": True,
    }
    if retry_skipped:
        outcome["retry_skipped"] = retry_skipped
    return outcome


class _PermanentRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Follow same-origin redirects, including 308 on Python 3.10.

    OpenProject 17.6 answers some deprecated API paths with a 308. The kit
    supports Python 3.10, where urllib raises the 308 as an error.
    """

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        source_origin = _url_origin(req.full_url)
        target_origin = _url_origin(newurl)
        if source_origin != target_origin:
            raise _RedirectRefused(source_origin, target_origin)
        return super().redirect_request(req, fp, 307 if code == 308 else code, msg, headers, newurl)

    def http_error_308(self, req, fp, code, msg, headers):
        return self.http_error_302(req, fp, code, msg, headers)


class _RedirectRefused(Exception):
    def __init__(self, source_origin, target_origin):
        super().__init__(f"redirect from {source_origin} to {target_origin} was refused")
        self.source_origin = source_origin
        self.target_origin = target_origin


def _url_origin(value):
    parsed = urllib.parse.urlsplit(value)
    scheme = parsed.scheme.lower()
    host = (parsed.hostname or "").lower()
    try:
        port = parsed.port
    except ValueError:
        port = None
    if port is None:
        port = 443 if scheme == "https" else 80 if scheme == "http" else None
    if not scheme or not host or port is None:
        return f"{scheme or '<missing>'}://{host or '<missing>'}:<invalid>"
    return f"{scheme}://{host}:{port}"


_opener = urllib.request.build_opener(_PermanentRedirectHandler)


def openproject_request_json(req, method, path, expected=(200, 201, 204), *, options=None, idempotent=False):
    options = options or openproject_request_options()
    timeout_seconds = options["timeout_seconds"]
    retries = options["retries"]
    retry_delay_seconds = options["retry_delay_seconds"]
    retry_allowed, retry_skipped = _request_retry_policy(req, method, idempotent)
    attempts = retries + 1 if retry_allowed else 1
    last_attempt = attempts - 1
    method_upper = method.upper()
    outcome_can_be_unknown = method_upper not in {"GET", "HEAD"} and not idempotent
    earlier_attempt_may_have_applied = False

    for attempt in range(attempts):
        try:
            with _opener.open(req, timeout=timeout_seconds) as resp:
                body = resp.read()
                if resp.status not in expected:
                    raise _runtime_error(
                        "openproject_unexpected_status",
                        method,
                        path,
                        attempt + 1,
                        timeout_seconds,
                        f"{method} {path} returned HTTP {resp.status}",
                        status=resp.status,
                    )
                if not body:
                    return resp.status, {}
                return resp.status, json.loads(body.decode())
        except _RedirectRefused as exc:
            raise _runtime_error(
                "openproject_redirect_refused",
                method,
                path,
                attempt + 1,
                timeout_seconds,
                str(exc),
                extra={
                    "from_origin": exc.source_origin,
                    "to_origin": exc.target_origin,
                },
            )
        except urllib.error.HTTPError as exc:
            try:
                parsed = _parse_error_body(exc)
            finally:
                exc.close()
            if exc.code in expected:
                return exc.code, parsed
            if exc.code in TRANSIENT_HTTP_STATUSES and attempt < last_attempt:
                if method_upper == "PATCH" and (exc.code == 408 or 500 <= exc.code <= 599):
                    earlier_attempt_may_have_applied = True
                time.sleep(retry_delay_seconds)
                continue
            if (
                method_upper == "PATCH" and exc.code == 409 and attempt > 0
                and earlier_attempt_may_have_applied
            ):
                extra = {
                    "retried": True,
                    "outcome_unknown": True,
                    "earlier_attempt_may_have_applied": True,
                }
            else:
                extra = (
                    _unknown_outcome(attempt, retry_skipped if not retry_allowed else "")
                    if outcome_can_be_unknown and (exc.code == 408 or 500 <= exc.code <= 599)
                    else None
                )
            raise _runtime_error(
                "openproject_http_error",
                method,
                path,
                attempt + 1,
                timeout_seconds,
                f"{method} {path} returned HTTP {exc.code}",
                status=exc.code,
                response=parsed,
                extra=extra,
            )
        except (TimeoutError, socket.timeout) as exc:
            if attempt < last_attempt:
                if method_upper == "PATCH":
                    earlier_attempt_may_have_applied = True
                time.sleep(retry_delay_seconds)
                continue
            raise _runtime_error(
                "openproject_request_timeout",
                method,
                path,
                attempt + 1,
                timeout_seconds,
                str(exc),
                extra=(
                    _unknown_outcome(attempt, retry_skipped if not retry_allowed else "")
                    if outcome_can_be_unknown else None
                ),
            )
        except urllib.error.URLError as exc:
            reason = getattr(exc, "reason", exc)
            if isinstance(reason, socket.timeout):
                code = "openproject_request_timeout"
            else:
                code = "openproject_network_error"
            if attempt < last_attempt:
                if method_upper == "PATCH":
                    earlier_attempt_may_have_applied = True
                time.sleep(retry_delay_seconds)
                continue
            raise _runtime_error(
                code,
                method,
                path,
                attempt + 1,
                timeout_seconds,
                str(reason),
                extra=(
                    _unknown_outcome(attempt, retry_skipped if not retry_allowed else "")
                    if outcome_can_be_unknown else None
                ),
            )

    raise _runtime_error(
        "openproject_request_failed",
        method,
        path,
        attempts,
        timeout_seconds,
        "OpenProject request failed without a response",
    )


def openproject_collect_pages(fetch_page, page_size):
    """Return every element of a paged OpenProject collection.

    `fetch_page(offset, page_size)` returns one collection document. The API v3
    `offset` is a page number starting at 1, not an element index.
    """
    elements = []
    offset = 1
    while True:
        page = fetch_page(offset, page_size)
        batch = (page.get("_embedded") or {}).get("elements") or []
        elements.extend(batch)
        total = int(page.get("total") or 0)
        if not batch or len(elements) >= total:
            return elements
        offset += 1
