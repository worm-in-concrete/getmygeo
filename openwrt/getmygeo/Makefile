include $(TOPDIR)/rules.mk

PKG_NAME:=getmygeo
PKG_VERSION?=0.1.0
PKG_RELEASE:=1

PKG_LICENSE:=GPL-3.0-only

PKG_TARGET_ARCH?=

include $(INCLUDE_DIR)/package.mk

ifneq ($(PKG_TARGET_ARCH),)
  override RSTRIP:=:
  override STRIP:=:
  GETMYGEO_PKGARCH:=$(PKG_TARGET_ARCH)
else
  GETMYGEO_PKGARCH:=$(ARCH_PACKAGES)
endif

define Package/getmygeo
  SECTION:=net
  CATEGORY:=Network
  TITLE:=Geo-list fetcher and converter daemon for OpenWrt
  USERID:=getmygeo:getmygeo
  PKGARCH:=$(GETMYGEO_PKGARCH)
endef

define Package/getmygeo/description
  Downloads, converts, merges, and schedules geo IP/domain lists (.dat, .srs,
  .mrs, sing-box JSON, dnsmasq, nftables, adblock, mihomo, plain) with
  parent/child privilege separation and an rpcd backend for LuCI.
endef

define Package/getmygeo/conffiles
/etc/config/getmygeo
/etc/default/getmygeo
endef

define Build/Prepare
	mkdir -p $(PKG_BUILD_DIR)
	if [ -d ./files ]; then $(CP) ./files/. $(PKG_BUILD_DIR)/; fi
endef

define Build/Compile
	@true
endef

define Package/getmygeo/install
	$(INSTALL_DIR) $(1)/usr/bin
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/usr/bin/getmygeo $(1)/usr/bin/getmygeo
	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/etc/init.d/getmygeo $(1)/etc/init.d/getmygeo
	$(INSTALL_DIR) $(1)/usr/libexec/rpcd
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/usr/libexec/rpcd/getmygeo $(1)/usr/libexec/rpcd/getmygeo
	$(INSTALL_DIR) $(1)/etc/config
	$(INSTALL_CONF) $(PKG_BUILD_DIR)/etc/config/getmygeo $(1)/etc/config/getmygeo
	$(INSTALL_DIR) $(1)/etc/default
	$(INSTALL_CONF) $(PKG_BUILD_DIR)/etc/default/getmygeo $(1)/etc/default/getmygeo
endef

define Package/getmygeo/postinst
#!/bin/sh
if [ -z "$${IPKG_INSTROOT}" ]; then
	if grep -q '^getmygeo:' /etc/group 2>/dev/null && [ -f /etc/config/getmygeo ]; then
		chown root:getmygeo /etc/config/getmygeo
		chmod 0640 /etc/config/getmygeo
	fi
	/etc/init.d/rpcd reload 2>/dev/null || true
fi
exit 0
endef

$(eval $(call BuildPackage,getmygeo))
