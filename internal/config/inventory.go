package config

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// InventoryFields follows Zabbix's stable, one-based inventory_link assignment.
// Limits are Unicode characters, matching host_inventory in the official schema.
var InventoryFields = []struct {
	Key, Export, Macro string
	Limit              int
}{
	{"type", "TYPE", "INVENTORY.TYPE", 10},
	{"type_full", "TYPE_FULL", "INVENTORY.TYPE.FULL", 64},
	{"name", "NAME", "INVENTORY.NAME", 255},
	{"alias", "ALIAS", "INVENTORY.ALIAS", 128},
	{"os", "OS", "INVENTORY.OS", 128},
	{"os_full", "OS_FULL", "INVENTORY.OS.FULL", 255},
	{"os_short", "OS_SHORT", "INVENTORY.OS.SHORT", 128},
	{"serialno_a", "SERIALNO_A", "INVENTORY.SERIALNO.A", 64},
	{"serialno_b", "SERIALNO_B", "INVENTORY.SERIALNO.B", 64},
	{"tag", "TAG", "INVENTORY.TAG", 255},
	{"asset_tag", "ASSET_TAG", "INVENTORY.ASSET.TAG", 64},
	{"macaddress_a", "MACADDRESS_A", "INVENTORY.MACADDRESS.A", 64},
	{"macaddress_b", "MACADDRESS_B", "INVENTORY.MACADDRESS.B", 64},
	{"hardware", "HARDWARE", "INVENTORY.HARDWARE", 255},
	{"hardware_full", "HARDWARE_FULL", "INVENTORY.HARDWARE.FULL", 65535},
	{"software", "SOFTWARE", "INVENTORY.SOFTWARE", 255},
	{"software_full", "SOFTWARE_FULL", "INVENTORY.SOFTWARE.FULL", 65535},
	{"software_app_a", "SOFTWARE_APP_A", "INVENTORY.SOFTWARE.APP.A", 64},
	{"software_app_b", "SOFTWARE_APP_B", "INVENTORY.SOFTWARE.APP.B", 64},
	{"software_app_c", "SOFTWARE_APP_C", "INVENTORY.SOFTWARE.APP.C", 64},
	{"software_app_d", "SOFTWARE_APP_D", "INVENTORY.SOFTWARE.APP.D", 64},
	{"software_app_e", "SOFTWARE_APP_E", "INVENTORY.SOFTWARE.APP.E", 64},
	{"contact", "CONTACT", "INVENTORY.CONTACT", 65535},
	{"location", "LOCATION", "INVENTORY.LOCATION", 65535},
	{"location_lat", "LOCATION_LAT", "INVENTORY.LOCATION.LAT", 16},
	{"location_lon", "LOCATION_LON", "INVENTORY.LOCATION.LON", 16},
	{"notes", "NOTES", "INVENTORY.NOTES", 65535},
	{"chassis", "CHASSIS", "INVENTORY.CHASSIS", 64},
	{"model", "MODEL", "INVENTORY.MODEL", 64},
	{"hw_arch", "HW_ARCH", "INVENTORY.HW.ARCH", 32},
	{"vendor", "VENDOR", "INVENTORY.VENDOR", 64},
	{"contract_number", "CONTRACT_NUMBER", "INVENTORY.CONTRACT.NUMBER", 64},
	{"installer_name", "INSTALLER_NAME", "INVENTORY.INSTALLER.NAME", 64},
	{"deployment_status", "DEPLOYMENT_STATUS", "INVENTORY.DEPLOYMENT.STATUS", 64},
	{"url_a", "URL_A", "INVENTORY.URL.A", 2048},
	{"url_b", "URL_B", "INVENTORY.URL.B", 2048},
	{"url_c", "URL_C", "INVENTORY.URL.C", 2048},
	{"host_networks", "HOST_NETWORKS", "INVENTORY.HOST.NETWORKS", 65535},
	{"host_netmask", "HOST_NETMASK", "INVENTORY.HOST.NETMASK", 39},
	{"host_router", "HOST_ROUTER", "INVENTORY.HOST.ROUTER", 39},
	{"oob_ip", "OOB_IP", "INVENTORY.OOB.IP", 39},
	{"oob_netmask", "OOB_NETMASK", "INVENTORY.OOB.NETMASK", 39},
	{"oob_router", "OOB_ROUTER", "INVENTORY.OOB.ROUTER", 39},
	{"date_hw_purchase", "DATE_HW_PURCHASE", "INVENTORY.HW.DATE.PURCHASE", 64},
	{"date_hw_install", "DATE_HW_INSTALL", "INVENTORY.HW.DATE.INSTALL", 64},
	{"date_hw_expiry", "DATE_HW_EXPIRY", "INVENTORY.HW.DATE.EXPIRY", 64},
	{"date_hw_decomm", "DATE_HW_DECOMM", "INVENTORY.HW.DATE.DECOMM", 64},
	{"site_address_a", "SITE_ADDRESS_A", "INVENTORY.SITE.ADDRESS.A", 128},
	{"site_address_b", "SITE_ADDRESS_B", "INVENTORY.SITE.ADDRESS.B", 128},
	{"site_address_c", "SITE_ADDRESS_C", "INVENTORY.SITE.ADDRESS.C", 128},
	{"site_city", "SITE_CITY", "INVENTORY.SITE.CITY", 128},
	{"site_state", "SITE_STATE", "INVENTORY.SITE.STATE", 64},
	{"site_country", "SITE_COUNTRY", "INVENTORY.SITE.COUNTRY", 64},
	{"site_zip", "SITE_ZIP", "INVENTORY.SITE.ZIP", 64},
	{"site_rack", "SITE_RACK", "INVENTORY.SITE.RACK", 128},
	{"site_notes", "SITE_NOTES", "INVENTORY.SITE.NOTES", 65535},
	{"poc_1_name", "POC_1_NAME", "INVENTORY.POC.PRIMARY.NAME", 128},
	{"poc_1_email", "POC_1_EMAIL", "INVENTORY.POC.PRIMARY.EMAIL", 128},
	{"poc_1_phone_a", "POC_1_PHONE_A", "INVENTORY.POC.PRIMARY.PHONE.A", 64},
	{"poc_1_phone_b", "POC_1_PHONE_B", "INVENTORY.POC.PRIMARY.PHONE.B", 64},
	{"poc_1_cell", "POC_1_CELL", "INVENTORY.POC.PRIMARY.CELL", 64},
	{"poc_1_screen", "POC_1_SCREEN", "INVENTORY.POC.PRIMARY.SCREEN", 64},
	{"poc_1_notes", "POC_1_NOTES", "INVENTORY.POC.PRIMARY.NOTES", 65535},
	{"poc_2_name", "POC_2_NAME", "INVENTORY.POC.SECONDARY.NAME", 128},
	{"poc_2_email", "POC_2_EMAIL", "INVENTORY.POC.SECONDARY.EMAIL", 128},
	{"poc_2_phone_a", "POC_2_PHONE_A", "INVENTORY.POC.SECONDARY.PHONE.A", 64},
	{"poc_2_phone_b", "POC_2_PHONE_B", "INVENTORY.POC.SECONDARY.PHONE.B", 64},
	{"poc_2_cell", "POC_2_CELL", "INVENTORY.POC.SECONDARY.CELL", 64},
	{"poc_2_screen", "POC_2_SCREEN", "INVENTORY.POC.SECONDARY.SCREEN", 64},
	{"poc_2_notes", "POC_2_NOTES", "INVENTORY.POC.SECONDARY.NOTES", 65535},
}

func InventoryField(link string) (string, error) {
	if link == "" || link == "0" || strings.EqualFold(link, "NONE") {
		return "", nil
	}
	for i, field := range InventoryFields {
		if link == strconv.Itoa(i+1) || link == field.Key || link == field.Export {
			return field.Key, nil
		}
	}
	return "", fmt.Errorf("invalid inventory_link %q", link)
}

func NormalizeInventoryMode(value string) (string, error) {
	switch strings.ToUpper(value) {
	case "-1", "DISABLED":
		return "DISABLED", nil
	case "0", "MANUAL":
		return "MANUAL", nil
	case "1", "AUTOMATIC":
		return "AUTOMATIC", nil
	}
	return "", fmt.Errorf("invalid inventory_mode %q", value)
}

func validateInventory(h *Host) error {
	var err error
	if h.InventoryMode == "" {
		h.InventoryMode = "DISABLED"
	}
	h.InventoryMode, err = NormalizeInventoryMode(h.InventoryMode)
	if err != nil {
		return err
	}
	for key, value := range h.Inventory {
		found := false
		for _, field := range InventoryFields {
			if key == field.Key {
				found = true
				if !utf8.ValidString(value) || utf8.RuneCountInString(value) > field.Limit || strings.ContainsRune(value, 0) {
					return fmt.Errorf("inventory.%s exceeds %d characters or contains invalid text", key, field.Limit)
				}
				break
			}
		}
		if !found {
			return fmt.Errorf("unknown inventory field %q", key)
		}
	}
	return nil
}
