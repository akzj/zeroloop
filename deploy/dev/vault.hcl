disable_mlock = true
api_addr = "http://127.0.0.1:18200"

storage "file" {
  path = "/vault/file"
}

listener "tcp" {
  address     = "127.0.0.1:18200"
  tls_disable = true
}
