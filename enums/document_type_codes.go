package enums

// SystemDocTypeCode is the stable, machine-readable identifier for a system
// document_types row (company_id IS NULL, is_system = true). It mirrors the
// row's `unique_name` column and is the value business logic across services
// should compare against — never the human-readable `name`.
type SystemDocTypeCode string

const (
	// GENERAL
	SystemDocCertificateOfLiabilityInsurance          SystemDocTypeCode = "CERTIFICATE_OF_LIABILITY_INSURANCE"
	SystemDocCarbCertificate                          SystemDocTypeCode = "CARB_CERTIFICATE"
	SystemDocCTPermit                                 SystemDocTypeCode = "CT_PERMIT"
	SystemDocDriverPolicyAndSafetyManual              SystemDocTypeCode = "DRIVER_POLICY_AND_SAFETY_MANUAL"
	SystemDocELDManual                                SystemDocTypeCode = "ELD_MANUAL"
	SystemDocIFTALicense                              SystemDocTypeCode = "IFTA_LICENSE"
	SystemDocKYPermit                                 SystemDocTypeCode = "KY_PERMIT"
	SystemDocMCAuthority                              SystemDocTypeCode = "MC_AUTHORITY"
	SystemDocPSSpottedLanternflyPermit                SystemDocTypeCode = "PS_SPOTTED_LANTERNFLY_PERMIT"
	SystemDocPSSpottedLanternflyQuarantineRegulations SystemDocTypeCode = "PS_SPOTTED_LANTERNFLY_QUARANTINE_REGULATIONS"
	// COMPANY (DEV-3093) — the rest of the BL-17 §17.4 Company tab set.
	SystemDocBMC91       SystemDocTypeCode = "BMC_91"
	SystemDocUCR         SystemDocTypeCode = "UCR"
	SystemDocUSDOTMCS150 SystemDocTypeCode = "USDOT_MCS_150"

	// TRUCK
	SystemDocNMPermit              SystemDocTypeCode = "NM_PERMIT"
	SystemDocNYPermit              SystemDocTypeCode = "NY_PERMIT"
	SystemDocORPermit              SystemDocTypeCode = "OR_PERMIT"
	SystemDocTruckAnnualInspection SystemDocTypeCode = "TRUCK_ANNUAL_INSPECTION"
	SystemDocTruckRegistration     SystemDocTypeCode = "TRUCK_REGISTRATION"
	SystemDocVehicleLeaseAgreement SystemDocTypeCode = "VEHICLE_LEASE_AGREEMENT"

	// TRAILER
	SystemDocTrailerAnnualInspection        SystemDocTypeCode = "TRAILER_ANNUAL_INSPECTION"
	SystemDocTrailerRegistration            SystemDocTypeCode = "TRAILER_REGISTRATION"
	SystemDocTrailerInsurance               SystemDocTypeCode = "TRAILER_INSURANCE"
	SystemDocTrailerPhysicalDamageInsurance SystemDocTypeCode = "TRAILER_PHYSICAL_DAMAGE_INSURANCE"
	SystemDocTrailerTitle                   SystemDocTypeCode = "TRAILER_TITLE"

	// SHIPMENT
	SystemDocRC            SystemDocTypeCode = "RC"
	SystemDocBOL           SystemDocTypeCode = "BOL"
	SystemDocPOD           SystemDocTypeCode = "POD"
	SystemDocInvoice       SystemDocTypeCode = "INVOICE"
	SystemDocShipmentOther SystemDocTypeCode = "SHIPMENT_OTHER"

	// DRIVER — the FMCSA driver qualification file (49 CFR 391.51) plus payroll.
	SystemPayStatement                SystemDocTypeCode = "PAY_STATEMENT"
	SystemDocDriverLicense            SystemDocTypeCode = "DRIVER_LICENSE"
	SystemDocDriverMedicalCard        SystemDocTypeCode = "DRIVER_MEDICAL_CARD"
	SystemDocDriverMVR                SystemDocTypeCode = "DRIVER_MVR"
	SystemDocDriverRoadTest           SystemDocTypeCode = "DRIVER_ROAD_TEST"
	SystemDocDriverApplication        SystemDocTypeCode = "DRIVER_APPLICATION"
	SystemDocDriverPreviousEmployment SystemDocTypeCode = "DRIVER_PREVIOUS_EMPLOYMENT"

	// CUSTOMER (DEV-2727) — a customer's (broker's) paperwork, kept on the
	// carrier's customer card. Agreement, credit application and W-9 never
	// expire; the bond and the certificate of insurance do.
	SystemDocCustomerBrokerCarrierAgreement SystemDocTypeCode = "CUSTOMER_BROKER_CARRIER_AGREEMENT"
	SystemDocCustomerCreditApplication      SystemDocTypeCode = "CUSTOMER_CREDIT_APPLICATION"
	SystemDocCustomerSuretyBond             SystemDocTypeCode = "CUSTOMER_SURETY_BOND"
	SystemDocCustomerW9                     SystemDocTypeCode = "CUSTOMER_W9"
	SystemDocCustomerCertificateOfInsurance SystemDocTypeCode = "CUSTOMER_CERTIFICATE_OF_INSURANCE"

	// Restricted DRIVER papers (DEV-3433, DEV-5902) — very private: SSN card
	// opens with private_data_view, drug test with compliance_restricted_view.
	// Neither expires nor is required.
	SystemDocDriverSSNCard  SystemDocTypeCode = "DRIVER_SSN_CARD"
	SystemDocDriverDrugTest SystemDocTypeCode = "DRIVER_DRUG_TEST"

	// TRUCK_OWNER (DEV-3433) — a truck owner's own paperwork. Never required and
	// never part of the dispatch check; the certificate of insurance expires.
	SystemDocTruckOwnerAgreement              SystemDocTypeCode = "TRUCK_OWNER_AGREEMENT"
	SystemDocTruckOwnerCertificateOfInsurance SystemDocTypeCode = "TRUCK_OWNER_CERTIFICATE_OF_INSURANCE"
	SystemDocTruckOwnerW9                     SystemDocTypeCode = "TRUCK_OWNER_W9"
	SystemDocTruckOwnerOther                  SystemDocTypeCode = "TRUCK_OWNER_OTHER"
	// DRIVER safety events (RMS M16 SOLO hold sources). Not required for any
	// holder: they never move a dispatch gate by themselves.
	SystemDocDriverDrugTestPreEmployment SystemDocTypeCode = "DRIVER_DRUG_TEST_PRE_EMPLOYMENT"
	SystemDocDriverDrugTestRandom        SystemDocTypeCode = "DRIVER_DRUG_TEST_RANDOM"
	SystemDocDriverDOTInspectionReport   SystemDocTypeCode = "DRIVER_DOT_INSPECTION_REPORT"
	SystemDocDriverCitation              SystemDocTypeCode = "DRIVER_CITATION"
	SystemDocDriverAccidentReport        SystemDocTypeCode = "DRIVER_ACCIDENT_REPORT"

	// Level 1 inspections (RMS M17 fact via files GetLatestComplianceDocs).
	SystemDocTruckLevel1Inspection   SystemDocTypeCode = "TRUCK_LEVEL1_INSPECTION"
	SystemDocTrailerLevel1Inspection SystemDocTypeCode = "TRAILER_LEVEL1_INSPECTION"
)

func (c SystemDocTypeCode) String() string { return string(c) }

func (c SystemDocTypeCode) IsValid() bool {
	switch c {
	case SystemDocCertificateOfLiabilityInsurance,
		SystemDocCarbCertificate,
		SystemDocCTPermit,
		SystemDocDriverPolicyAndSafetyManual,
		SystemDocELDManual,
		SystemDocIFTALicense,
		SystemDocKYPermit,
		SystemDocMCAuthority,
		SystemDocPSSpottedLanternflyPermit,
		SystemDocPSSpottedLanternflyQuarantineRegulations,
		SystemDocBMC91,
		SystemDocUCR,
		SystemDocUSDOTMCS150,
		SystemDocNMPermit,
		SystemDocNYPermit,
		SystemDocORPermit,
		SystemDocTruckAnnualInspection,
		SystemDocTruckRegistration,
		SystemDocVehicleLeaseAgreement,
		SystemDocTrailerAnnualInspection,
		SystemDocTrailerRegistration,
		SystemDocTrailerInsurance,
		SystemDocTrailerPhysicalDamageInsurance,
		SystemDocTrailerTitle,
		SystemDocRC,
		SystemDocBOL,
		SystemDocPOD,
		SystemDocInvoice,
		SystemDocShipmentOther,
		SystemPayStatement,
		SystemDocDriverLicense,
		SystemDocDriverMedicalCard,
		SystemDocDriverMVR,
		SystemDocDriverRoadTest,
		SystemDocDriverApplication,
		SystemDocDriverPreviousEmployment,
		SystemDocCustomerBrokerCarrierAgreement,
		SystemDocCustomerCreditApplication,
		SystemDocCustomerSuretyBond,
		SystemDocCustomerW9,
		SystemDocCustomerCertificateOfInsurance,
		SystemDocDriverSSNCard,
		SystemDocDriverDrugTest,
		SystemDocTruckOwnerAgreement,
		SystemDocTruckOwnerCertificateOfInsurance,
		SystemDocTruckOwnerW9,
		SystemDocTruckOwnerOther,
		SystemDocDriverDrugTestPreEmployment,
		SystemDocDriverDrugTestRandom,
		SystemDocDriverDOTInspectionReport,
		SystemDocDriverCitation,
		SystemDocDriverAccidentReport,
		SystemDocTruckLevel1Inspection,
		SystemDocTrailerLevel1Inspection:
		return true
	default:
		return false
	}
}
