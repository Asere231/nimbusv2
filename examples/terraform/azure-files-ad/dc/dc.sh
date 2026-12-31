#!/bin/sh
# What the domain controller of the example is asked to do. It is the domain
# CORP.TEST, made anew each time its container is.
set -e
database='
from samba.auth import system_session
from samba.param import LoadParm
from samba.samdb import SamDB
lp = LoadParm()
lp.load_default()
db = SamDB(lp=lp, session_info=system_session())
def find(name):
    return db.search(expression="(sAMAccountName=%s$)" % name, attrs=["objectSid"])
'

case "$1" in
run)
  rm -f /etc/samba/smb.conf
  samba-tool domain provision --realm=CORP.TEST --domain=CORP --server-role=dc --dns-backend=NONE \
    --adminpass="$(head -c 18 /dev/urandom | base64)Aa1" --option="posix:eadb=/var/lib/samba/private/eadb.tdb" >/dev/null 2>&1
  cat > /etc/krb5.conf <<K
[libdefaults]
  default_realm = CORP.TEST
  dns_lookup_kdc = false
  dns_canonicalize_hostname = false
  rdns = false
[realms]
  CORP.TEST = {
    kdc = 127.0.0.1
  }
K
  exec samba -i -M single </dev/null
  ;;
ready) # has it begun?
  netstat -ltn | grep -q ':88 ' && samba-tool user list 2>/dev/null | grep -q Administrator
  ;;
user) # NAME PASSWORD [GROUP]
  samba-tool user create "$2" "$3" >/dev/null
  if [ -n "$4" ]; then
    samba-tool group list | grep -qx "$4" || samba-tool group add "$4" >/dev/null
    samba-tool group addmembers "$4" "$2" >/dev/null
  fi
  ;;
account) # NAME HOST: the object that stands for a storage account
  samba-tool computer create "$2" >/dev/null
  samba-tool spn add "cifs/$3" "$2\$" >/dev/null
  # Tickets for it are to be AES. Without this a domain may make them RC4.
  python3 - "$2" <<P
import sys, ldb
$database
m = ldb.Message(find(sys.argv[1])[0].dn)
m["to"] = ldb.MessageElement("24", ldb.FLAG_MOD_REPLACE, "msDS-SupportedEncryptionTypes")
db.modify(m)
P
  ;;
password) # NAME PASSWORD: what the storage account shares with the domain
  samba-tool user setpassword "$2\$" --newpassword="$3" >/dev/null
  ;;
facts) # NAME: what the storage account is told of the domain
  python3 - "$2" <<P
import sys, ldb
from samba.dcerpc import misc, security
from samba.ndr import ndr_unpack
$database
root = db.search(base=db.domain_dn(), scope=ldb.SCOPE_BASE, attrs=["objectGUID"])[0]
print('domain_sid  = "%s"' % db.get_domain_sid())
print('domain_guid = "%s"' % ndr_unpack(misc.GUID, root["objectGUID"][0]))
print('storage_sid = "%s"' % ndr_unpack(security.dom_sid, find(sys.argv[1])[0]["objectSid"][0]))
P
  ;;
as) # USER PASSWORD HOST PORT SHARE COMMANDS: mounts the share as a user, with a ticket
  export KRB5CCNAME="/tmp/ticket-$2"
  echo "$3" | kinit "$2@CORP.TEST" >/dev/null 2>&1
  smbclient "//$4/$6" -p "$5" --use-kerberos=required --use-krb5-ccache="$KRB5CCNAME" -m SMB3 -c "$7" 2>&1
  ;;
mkdir) # HOST PORT SHARE KEY PATH NAME:RIGHT...: a directory, and who alone may do what in it
  # Over REST with the account's key, because it can say the permissions (as SDDL)
  # and Samba's smbcacls can name no port. FA is all, FR reading, 0x1301bf changing.
  host=$2 port=$3 share=$4 key=$5 path=$6
  shift 6
  list=
  for one in "$@"; do
    name=${one%:*}
    sid=$( (samba-tool user show "$name" || samba-tool group show "$name") 2>/dev/null | sed -n 's/^objectSid: //p')
    list="$list(A;OICI;${one#*:};;;$sid)"
  done
  python3 - "$host" "$port" "$share" "$key" "$path" "O:SYG:SYD:P$list" <<'P'
import sys, base64, hashlib, hmac, ssl, urllib.request
from email.utils import formatdate
from urllib.parse import urlencode
host, port, share, key, path, sddl = sys.argv[1:]
account = host.split(".")[0]
def put(**query):
    said = {"x-ms-date": formatdate(usegmt=True), "x-ms-file-permission": sddl, "x-ms-version": "2023-11-03"}
    text = "PUT" + "\n" * 12 + "".join("%s:%s\n" % h for h in sorted(said.items())) + "/%s/%s/%s" % (account, share, path)
    text += "".join("\n%s:%s" % q for q in sorted(query.items()))
    mac = base64.b64encode(hmac.new(base64.b64decode(key), text.encode(), hashlib.sha256).digest()).decode()
    request = urllib.request.Request("https://%s:%s/%s/%s?%s" % (host, port, share, path, urlencode(query)), b"", method="PUT",
        headers={**said, "Authorization": "SharedKey %s:%s" % (account, mac), "Content-Type": ""})
    # This computer's own Nimbus, whose certificate the container does not know.
    urllib.request.urlopen(request, context=ssl._create_unverified_context())
try:
    put(restype="directory")
except urllib.error.HTTPError as e:
    if e.code != 409:
        raise
    put(restype="directory", comp="properties") # it is there
P
  ;;
*)
  echo "dc: run, ready, user, account, password, facts, as or mkdir" >&2
  exit 2
  ;;
esac
