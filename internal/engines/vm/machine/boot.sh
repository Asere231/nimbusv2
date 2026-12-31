#!/bin/sh
# In the machine, at each boot, before its user data: what a container gets from
# Docker. The disk this is on is mounted at /run/nimbus.
cd /run/nimbus || exit 0
between() { # the lines of $1 that are Nimbus's become those of $2
  mark=nimbus$3
  { awk -v mark="$mark" '$0 == "# " mark " {" {ours=1} !ours; $0 == "# " mark " }" {ours=0}' "$1"; echo "# $mark {"; cat "$2"; echo "# $mark }"; } > "$1.nimbus" && cat "$1.nimbus" > "$1"
  rm -f "$1.nimbus"
}
# Ubuntu asks servers on the internet for random numbers and for snaps, and
# its first boot waits for them. The machine has random numbers (virtio-rng).
systemctl --no-block stop pollinate.service snapd.seeded.service 2>/dev/null
between /etc/hosts hosts
# Not at a restart from inside, when what Nimbus has told it since is newer.
[ ! -f names ] || cmp -s started /var/lib/nimbus-started || { between /etc/hosts names ' names' && cp started /var/lib/nimbus-started; }
between /etc/environment environment
# Amazon Linux does not read that for whoever becomes another user.
sed "s/'/'\\\\''/g; s/^\\([A-Za-z_][A-Za-z0-9_]*\\)=\"\\(.*\\)\"\$/export \\1='\\2'/" environment > /etc/profile.d/nimbus.sh
# Where the Red Hat family, SUSE and Debian have certificates of one's own.
trust=/usr/local/share/ca-certificates refresh=update-ca-certificates
[ ! -d /etc/pki/trust/anchors ] || trust=/etc/pki/trust/anchors
[ ! -d /etc/pki/ca-trust/source/anchors ] || trust=/etc/pki/ca-trust/source/anchors refresh=update-ca-trust
if [ -f ca.crt ] && ! cmp -s ca.crt $trust/nimbus.crt; then
  mkdir -p $trust && cp ca.crt $trust/nimbus.crt && $refresh > /dev/null 2>&1
fi
# Likewise: at another boot this list may be an old one, and Nimbus tells it anew.
[ -e /etc/nimbus-disks ] || ! grep -q . disks 2>/dev/null || sh disks.sh < disks
install -m 700 logins.sh /usr/local/sbin/nimbus-logins
# Only at its first boot: what is on this disk is from then, and a key may have gone
# since. Nimbus says who may log in before it lets anybody.
[ -e /var/lib/nimbus-logins ] || { printf 'root\t'; cat key.pub; cat logins; } | nimbus-logins
[ -e /var/log/nimbus-boot.log ] || ln -s cloud-init-output.log /var/log/nimbus-boot.log
