"""Store a new version of a secret that is about to end.

Only the standard library, so that both requests can be read. With the packages
azure-identity and azure-keyvault-secrets the same is
SecretClient(vault_url, ManagedIdentityCredential()) and set_secret.
"""

import json
import os
import secrets
import time
import urllib.request

import azure.functions as func

VAULT = "https://vault.azure.net"
API = "api-version=7.4"
DAY = 24 * 3600


def ask(url, headers, body=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, headers=headers, method="PUT" if data else "GET")
    with urllib.request.urlopen(req, timeout=20) as answer:
        return json.load(answer)


def main(event: func.EventGridEvent):
    name = event.get_json()["ObjectName"]

    # The platform's two variables: where to ask for a token, and the header that
    # shows it is this app asking.
    token = ask(
        os.environ["IDENTITY_ENDPOINT"] + f"?api-version=2019-08-01&resource={VAULT}",
        {"X-IDENTITY-HEADER": os.environ["IDENTITY_HEADER"]},
    )["access_token"]
    headers = {"Authorization": "Bearer " + token, "Content-Type": "application/json"}
    url = f"{os.environ['VAULT_URI'].rstrip('/')}/secrets/{name}?{API}"

    # An event can come twice, and the second must not make a third version.
    now = int(time.time())
    if ask(url, headers)["attributes"].get("exp", 0) > now + 30 * DAY:
        print(f"NIMBUS-ROTATE {name} is new already", flush=True)
        return

    # Here a real function would first give the new password to the database.
    made = ask(url, headers, {"value": secrets.token_urlsafe(24), "attributes": {"exp": now + 90 * DAY}})
    print(f"NIMBUS-ROTATED {made['id']}", flush=True)
