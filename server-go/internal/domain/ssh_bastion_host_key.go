package domain

// SSHBastionHostKeyPath is where the SSH bastion's one host key lives in the
// vault (EXC-966). Only the bastion's own token reads it.
const SSHBastionHostKeyPath = "ssh-bastion/host-key"

// SSHBastionSecretPrefix is the part of the vault that holds the bastion's
// secrets; nobody but a token granted the exact secret reads under it.
const SSHBastionSecretPrefix = "ssh-bastion/"

// SSHBastionPrincipal is the service principal the bastion runs as, the only
// one that may hold its capabilities.
const SSHBastionPrincipal = "svc-ssh-bastion"
