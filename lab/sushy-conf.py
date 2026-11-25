# sushy-emulator configuration for local KVM/libvirt Redfish testing.
SUSHY_EMULATOR_LISTEN_IP = "0.0.0.0"
SUSHY_EMULATOR_LISTEN_PORT = 8001

SUSHY_EMULATOR_SSL_CERT = None
SUSHY_EMULATOR_SSL_KEY = None

SUSHY_EMULATOR_AUTH_FILE = "/root/sushy/auth.htpasswd"
SUSHY_EMULATOR_LIBVIRT_URI = "qemu:///system"
SUSHY_EMULATOR_FEATURE_SET = "full"
SUSHY_EMULATOR_STORAGE_POOL = "default"
