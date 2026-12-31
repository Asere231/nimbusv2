# What a virtual machine runs in: QEMU, passt for its network, and an SSH client
# for `nimbus ssh`. `nimbus vm get` builds it.
FROM alpine:3.23
RUN apk add --no-cache qemu-system-$(uname -m) qemu-img passt openssh-client-default openssh-keygen
COPY machine guest /usr/local/bin/
RUN chmod 755 /usr/local/bin/machine /usr/local/bin/guest
# Ubuntu has an AppArmor profile for whatever is /usr/bin/passt, in a container
# as well, and it keeps passt from our socket. So it is somewhere else.
RUN mkdir /usr/local/lib/passt && cp /usr/bin/passt* /usr/local/lib/passt/
