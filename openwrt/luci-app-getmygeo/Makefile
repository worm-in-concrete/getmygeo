include $(TOPDIR)/rules.mk

PKG_NAME:=luci-app-getmygeo
PKG_VERSION?=0.1.0
PKG_RELEASE:=1

PKG_LICENSE:=GPL-3.0-only

LUCI_TITLE:=LuCI interface for getmygeo
LUCI_DEPENDS:=+getmygeo +luci-base
LUCI_PKGARCH:=all

include $(INCLUDE_DIR)/package.mk

define Package/luci-app-getmygeo
  SECTION:=luci
  CATEGORY:=LuCI
  SUBMENU:=3. Applications
  TITLE:=$(LUCI_TITLE)
  DEPENDS:=$(LUCI_DEPENDS)
  PKGARCH:=$(LUCI_PKGARCH)
endef

define Package/luci-app-getmygeo/description
  Web UI for managing getmygeo lists, groups, configuration, and proxy checks
  inside OpenWrt LuCI.
endef

define Build/Prepare
	mkdir -p $(PKG_BUILD_DIR)
	if [ -d ./files ]; then $(CP) ./files/. $(PKG_BUILD_DIR)/; fi
endef

define Build/Compile
	@true
endef

define Package/luci-app-getmygeo/install
	$(INSTALL_DIR) $(1)/usr $(1)/www
	$(CP) $(PKG_BUILD_DIR)/usr/. $(1)/usr/
	$(CP) $(PKG_BUILD_DIR)/www/. $(1)/www/
	find $(1)/usr $(1)/www -type d -exec chmod 0755 {} +
	find $(1)/usr $(1)/www -type f -exec chmod 0644 {} +
endef

define Package/luci-app-getmygeo/postinst
#!/bin/sh
if [ -z "$${IPKG_INSTROOT}" ]; then
	rm -rf /tmp/luci-indexcache* /tmp/luci-modulecache/* 2>/dev/null || true
	/etc/init.d/rpcd reload 2>/dev/null || true
fi
exit 0
endef

$(eval $(call BuildPackage,luci-app-getmygeo))
