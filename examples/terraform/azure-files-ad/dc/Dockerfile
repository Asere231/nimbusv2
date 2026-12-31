# A domain controller: Samba's Active Directory, with a Kerberos server in it, and
# Samba's own client to mount the share with.
FROM alpine:3.23
RUN apk add --no-cache samba-dc samba-client krb5
COPY dc.sh /usr/local/bin/dc
RUN chmod +x /usr/local/bin/dc
CMD ["dc", "run"]
