FROM alpine:3.23
RUN apk add --no-cache strongswan iptables bird \
 && printf 'charon {\n  install_routes = no\n}\n' > /etc/strongswan.d/nimbus.conf
COPY end device status /
