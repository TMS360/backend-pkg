package samsara

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TMS360/backend-pkg/config"
)

// ErrInvalidCredentials is returned by TestConnection when the Samsara API
// rejects the configured API key with a 401 or 403 status.
var ErrInvalidCredentials = errors.New("samsara: invalid credentials")

// ErrNotFound is returned by doRequest when Samsara responds with 404.
// Deletes treat it as success: the resource is already gone, which is the
// state the caller wanted anyway.
var ErrNotFound = errors.New("samsara: not found")

// AuthError is returned by doRequest when Samsara responds with 401 or 403.
// Callers use IsAuthError to detect this case and stop polling the tenant.
type AuthError struct {
	StatusCode int
	Body       string
	RequestID  string
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("samsara auth failed (status %d, request_id=%s): %s", e.StatusCode, e.RequestID, e.Body)
}

// IsAuthError reports whether err (or any error it wraps) is a *AuthError.
func IsAuthError(err error) bool {
	var ae *AuthError
	return errors.As(err, &ae)
}

// capabilityRefusalMarkers — слова, которыми Samsara отвечает "этой величины у
// вас нет по тарифу/скоупу", а не "ключ неверный". Ключ у тенанта при этом
// рабочий, поэтому такой отказ НЕЛЬЗЯ трактовать как поломку интеграции.
var capabilityRefusalMarkers = []string{
	"license",
	"entitle",
	"not enabled",
	"permission",
	"scope",
}

// invalidStatTypeMarker is Samsara's 400 answer to a `types=` value it does not
// know ("Invalid stat type(s): defFluidMilliPercent", 2026-11-12).
const invalidStatTypeMarker = "invalid stat type"

// IsCapabilityError reports whether Samsara refused the request because the
// tenant's plan or token does not cover the data asked for, rather than because
// the token is wrong. Callers must keep the integration alive on true: the rest
// of the tenant's data is still perfectly readable with the same key.
func IsCapabilityError(err error) bool {
	// A 400 "Invalid stat type(s): x" means Samsara does not know a type we
	// asked for. The key still works, so the caller drops the optional types
	// and keeps the poll going, the same as for a plan refusal.
	if err != nil && strings.Contains(strings.ToLower(err.Error()), invalidStatTypeMarker) {
		return true
	}
	var ae *AuthError
	if !errors.As(err, &ae) || ae.StatusCode != http.StatusForbidden {
		return false
	}
	body := strings.ToLower(ae.Body)
	for _, marker := range capabilityRefusalMarkers {
		if strings.Contains(body, marker) {
			return true
		}
	}
	return false
}

// RefusalMessage returns Samsara's own wording for a refusal, so the operator
// sees what Samsara said and not a message we invented. Falls back to the raw
// body when it is not the usual {"message": "..."} envelope.
func RefusalMessage(err error) string {
	var ae *AuthError
	if err == nil {
		return ""
	}
	if !errors.As(err, &ae) {
		// A plain "API request failed with status 400: {...}" error carries
		// Samsara's body after the status; read its message from there.
		text := err.Error()
		var envelope struct {
			Message string `json:"message"`
		}
		if i := strings.Index(text, "{"); i >= 0 && json.Unmarshal([]byte(text[i:]), &envelope) == nil {
			return envelope.Message
		}
		return ""
	}
	var envelope struct {
		Message string `json:"message"`
	}
	if jsonErr := json.Unmarshal([]byte(ae.Body), &envelope); jsonErr == nil && envelope.Message != "" {
		return envelope.Message
	}
	return strings.TrimSpace(ae.Body)
}

// VehicleInfo - информация о транспортном средстве
type VehicleInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Vin  string `json:"vin"`
	// DEV-5425: names from Samsara's public API docs, not yet seen on a live
	// answer. A field Samsara leaves out stays empty.
	LicensePlate string    `json:"licensePlate"`
	Make         string    `json:"make"`
	Model        string    `json:"model"`
	Year         LooseYear `json:"year"`
	Serial       string    `json:"serial"`
}

type VehicleListResponse struct {
	Data       []VehicleInfo `json:"data"`
	Pagination Pagination    `json:"pagination,omitempty"`
}

// GpsCoordinates - GPS координаты транспорта
type GpsCoordinates struct {
	Time       string  `json:"time"`
	Latitude   float64 `json:"latitude"`
	Longitude  float64 `json:"longitude"`
	Heading    float64 `json:"headingDegrees"`
	Speed      float64 `json:"speedMilesPerHour"`
	ReverseGeo struct {
		FormattedLocation string `json:"formattedLocation"`
	} `json:"reverseGeo"`
	Address struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"address"`
	IsEcuSpeed bool `json:"isEcuSpeed"`
}

// FuelPercent - данные об уровне топлива
type FuelPercent struct {
	Value float64 `json:"value"`
	Time  string  `json:"time"`
}

// OdometerSample - одно показание одометра {time, value} в метрах.
// Samsara отдаёт его на том же /fleet/vehicles/stats, что и GPS (DEV-2251).
type OdometerSample struct {
	Value float64 `json:"value"`
	Time  string  `json:"time"`
}

// DefFluidSample - одно показание уровня DEF (жидкость для очистки выхлопа).
// Samsara отдаёт его в МИЛЛИ-процентах: 52000 означает 52%. Имя типа
// статистики и единица зафиксированы здесь, чтобы делить на 1000 приходилось
// ровно в одном месте.
type DefFluidSample struct {
	Value float64 `json:"value"`
	Time  string  `json:"time"`
}

// VehicleLocation - местоположение транспорта с GPS
type VehicleLocation struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	Vin          string                 `json:"vin,omitempty"`
	ExternalIDs  map[string]interface{} `json:"externalIds,omitempty"`
	Gps          *GpsCoordinates        `json:"gps"`
	FuelPercents *FuelPercent           `json:"fuelPercents"`
	// Уровень DEF. Приходит только если тип статистики запрошен И тариф
	// Samsara его покрывает, поэтому указатель, а не значение.
	DefFluidMilliPercent *DefFluidSample `json:"defLevelMilliPercent,omitempty"`
	// Одометр: obd точнее, gps — расчётный запасной вариант.
	ObdOdometerMeters *OdometerSample `json:"obdOdometerMeters,omitempty"`
	GpsOdometerMeters *OdometerSample `json:"gpsOdometerMeters,omitempty"`
}

type VehicleLocationResponse struct {
	Data       []VehicleLocation `json:"data"`
	Pagination Pagination        `json:"pagination"`
}

// VehicleLocationFeed — feed response where gps is an array, not a single object
type VehicleLocationFeed struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	ExternalIDs  map[string]interface{} `json:"externalIds,omitempty"`
	Gps          []GpsCoordinates       `json:"gps"`          // feed returns array
	FuelPercents []FuelPercent          `json:"fuelPercents"` // feed returns array
	// feed returns DEF as an array too
	DefFluidMilliPercent []DefFluidSample `json:"defLevelMilliPercent,omitempty"`
	// feed returns odometer as an array too
	ObdOdometerMeters []OdometerSample `json:"obdOdometerMeters,omitempty"`
	GpsOdometerMeters []OdometerSample `json:"gpsOdometerMeters,omitempty"`
}

type VehicleLocationFeedResponse struct {
	Data       []VehicleLocationFeed `json:"data"`
	Pagination Pagination            `json:"pagination"`
}

// ============================================================================
// СТРУКТУРЫ ДЛЯ ДАТЧИКОВ ТЕМПЕРАТУРЫ/ВЛАЖНОСТИ
// ============================================================================

// SensorInfo - информация о датчике
type SensorInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Serial     string `json:"serial,omitempty"`
	MacAddress string `json:"macAddress,omitempty"`
}

// TemperatureData - данные температуры
type TemperatureData struct {
	AmbientTemperatureMilliC int    `json:"ambientTemperatureMilliC"`         // Температура в милли-Цельсиях
	ProbeTemperatureMilliC   int    `json:"probeTemperatureMilliC,omitempty"` // Температура щупа
	Time                     int64  `json:"time"`                             // Unix timestamp в миллисекундах
	Name                     string `json:"name"`
	ID                       int64  `json:"id"`
}

// HumidityData - данные влажности
type HumidityData struct {
	HumidityPercent int    `json:"humidityPercent"` // Влажность в процентах
	Time            int64  `json:"time"`
	Name            string `json:"name"`
	ID              int64  `json:"id"`
}

// SensorHistoryData - исторические данные датчика
type SensorHistoryData struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Series []struct {
		Field  string `json:"field"` // "ambientTemperature", "probeTemperature", "humidity"
		Values []struct {
			Value int   `json:"value"`
			Time  int64 `json:"timeMs"`
		} `json:"values"`
	} `json:"series"`
}

// TemperatureResponse - ответ на запрос температуры
type TemperatureResponse struct {
	Sensors []TemperatureData `json:"sensors"`
}

// HumidityResponse - ответ на запрос влажности
type HumidityResponse struct {
	Sensors []HumidityData `json:"sensors"`
}

// SensorListResponse - список датчиков
type SensorListResponse struct {
	Sensors []SensorInfo `json:"sensors"`
}

// ============================================================================
// СТРУКТУРЫ ДЛЯ GEOFENCING (ГЕОЗОНЫ)
// ============================================================================

// CircleGeofence - круговая геозона
type CircleGeofence struct {
	RadiusMeters int     `json:"radiusMeters"`
	Latitude     float64 `json:"latitude,omitempty"`
	Longitude    float64 `json:"longitude,omitempty"`
}

// PolygonVertex - вершина полигона
type PolygonVertex struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

// PolygonGeofence - полигональная геозона
type PolygonGeofence struct {
	Vertices []PolygonVertex `json:"vertices"`
}

// Geofence - геозона (круг или полигон)
type Geofence struct {
	Circle  *CircleGeofence  `json:"circle,omitempty"`
	Polygon *PolygonGeofence `json:"polygon,omitempty"`
}

// Address - адрес с геозоной
type Address struct {
	ID               string            `json:"id,omitempty"`
	Name             string            `json:"name"`
	FormattedAddress string            `json:"formattedAddress"`
	Geofence         Geofence          `json:"geofence"`
	Latitude         float64           `json:"latitude,omitempty"`
	Longitude        float64           `json:"longitude,omitempty"`
	CreatedAtTime    string            `json:"createdAtTime,omitempty"`
	ExternalIDs      map[string]string `json:"externalIds,omitempty"`
}

type AddressResponse struct {
	Data Address `json:"data"`
}

type AddressListResponse struct {
	Data       []Address  `json:"data"`
	Pagination Pagination `json:"pagination,omitempty"`
}

type Pagination struct {
	EndCursor   string `json:"endCursor"`
	HasNextPage bool   `json:"hasNextPage"`
}

// WebhookCustomHeader - кастомные заголовки для webhook
type WebhookCustomHeader struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// WebhookDefinition - конфигурация webhook
type WebhookDefinition struct {
	ID            string                `json:"id,omitempty"`
	Name          string                `json:"name"`
	URL           string                `json:"url"`
	Version       string                `json:"version,omitempty"` // e.g., "2018-01-01" / "2024-12-20"
	EventTypes    []string              `json:"eventTypes,omitempty"`
	CustomHeaders []WebhookCustomHeader `json:"customHeaders,omitempty"`
	Enabled       bool                  `json:"enabled,omitempty"`
	SecretKey     string                `json:"secretKey,omitempty"` // returned by POST /webhooks; used to verify HMAC signatures
	CreatedAtTime string                `json:"createdAtTime,omitempty"`
	UpdatedAtTime string                `json:"updatedAtTime,omitempty"`
}

type WebhookResponse struct {
	Data WebhookDefinition `json:"data"`
}

type WebhookListResponse struct {
	Data       []WebhookDefinition `json:"data"`
	Pagination Pagination          `json:"pagination,omitempty"`
}

// WebhookEventType - типы событий webhook
type WebhookEventType string

const (
	EventTypeAlert                 WebhookEventType = "AlertIncident"
	EventTypeAddressCreated        WebhookEventType = "AddressCreated"
	EventTypeGeofenceEntry         WebhookEventType = "GeofenceEntry"
	EventTypeGeofenceExit          WebhookEventType = "GeofenceExit"
	EventTypeAddressUpdated        WebhookEventType = "AddressUpdated"
	EventTypeAddressDeleted        WebhookEventType = "AddressDeleted"
	EventTypeVehicleUpdated        WebhookEventType = "VehicleUpdated"
	EventTypeDriverUpdated         WebhookEventType = "DriverUpdated"
	EventTypeEngineFaultOn         WebhookEventType = "EngineFaultOn"
	EventTypeEngineFaultOff        WebhookEventType = "EngineFaultOff"
	EventTypeIssueCreated          WebhookEventType = "IssueCreated"
	EventTypePredictiveMaintenance WebhookEventType = "PredictiveMaintenanceAlert"
	EventTypeGatewayUnplugged      WebhookEventType = "GatewayUnplugged"
	EventTypeDvirSubmitted         WebhookEventType = "DvirSubmitted"
	EventTypeMissingDvirPastDue    WebhookEventType = "MissingDvirPastDue"
	EventTypeSevereSpeedingStarted WebhookEventType = "SevereSpeedingStarted"
	EventTypeSevereSpeedingEnded   WebhookEventType = "SevereSpeedingEnded"
	EventTypeSpeedingEventStarted  WebhookEventType = "SpeedingEventStarted"
	EventTypeSpeedingEventEnded    WebhookEventType = "SpeedingEventEnded"
	EventTypeSuddenFuelLevelDrop   WebhookEventType = "SuddenFuelLevelDrop"
	EventTypeSuddenFuelLevelRise   WebhookEventType = "SuddenFuelLevelRise"
)

// AlertConditionID - типы условий для алертов
type AlertConditionID string

const (
	AlertConditionDeviceLocationInsideGeofence  AlertConditionID = "DeviceLocationInsideGeofence"
	AlertConditionDeviceLocationOutsideGeofence AlertConditionID = "DeviceLocationOutsideGeofence"
	AlertConditionDeviceMovement                AlertConditionID = "DeviceMovement"
	AlertConditionDeviceSpeedAbove              AlertConditionID = "DeviceSpeedAbove"
	AlertConditionDeviceSpeedAboveSpeedLimit    AlertConditionID = "DeviceSpeedAboveSpeedLimit"
	AlertConditionEngineIdle                    AlertConditionID = "EngineIdle"
	AlertConditionDeviceHasVehicleFault         AlertConditionID = "DeviceHasVehicleFault"
	AlertConditionDeviceUnplugged               AlertConditionID = "DeviceUnplugged"
	AlertConditionHarshEvent                    AlertConditionID = "HarshEvent"
	AlertConditionTemperatureAbove              AlertConditionID = "TemperatureAbove"
	AlertConditionTemperatureBelow              AlertConditionID = "TemperatureBelow"
	AlertConditionHumidityAbove                 AlertConditionID = "HumidityAbove"
	AlertConditionHumidityBelow                 AlertConditionID = "HumidityBelow"
	AlertConditionDoorOpen                      AlertConditionID = "DoorActivated"
	AlertConditionDoorClosed                    AlertConditionID = "DoorDeactivated"
	AlertConditionReeferTemperatureAbove        AlertConditionID = "ReeferTemperatureAboveSetPoint"
	AlertConditionReeferTemperatureBelow        AlertConditionID = "ReeferTemperatureBelowSetPoint"
)

// WebhookEvent - событие webhook от Samsara
type WebhookEvent struct {
	EventID   string           `json:"eventId"`
	EventMs   int64            `json:"eventMs"`
	EventType WebhookEventType `json:"eventType"`
	OrgID     int              `json:"orgId,omitempty"`
	WebhookID string           `json:"webhookId,omitempty"`
	Event     json.RawMessage  `json:"event"`

	// Webhooks 2.0 sends these two instead of eventMs and event.
	// ParseWebhookRequest copies them into EventMs and Event.
	EventTime string          `json:"eventTime,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// AlertEvent - событие алерта
type AlertEvent struct {
	AlertEventURL             string           `json:"alertEventUrl"`
	AlertConditionDescription string           `json:"alertConditionDescription"`
	AlertConditionID          AlertConditionID `json:"alertConditionId"`
	Details                   string           `json:"details"`
	OrgID                     int              `json:"orgId"`
	Resolved                  bool             `json:"resolved"`
	StartMs                   int64            `json:"startMs"`
	Summary                   string           `json:"summary"`

	Device *AlertDevice `json:"device,omitempty"`

	Driver *struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"driver,omitempty"`
}

// AlertDevice is the vehicle an alert is about. Webhooks 2.0 sends no VIN.
type AlertDevice struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Serial string `json:"serial"`
	VIN    string `json:"vin,omitempty"`
}

// Alert Trigger Type IDs.
// Значения сверены с developers.samsara.com/reference/getconfigurations (DEV-1989).
// До этого пять из них были неверными: заказывая "простой двигателя" по id 1020,
// мы на самом деле просили выезд из геозоны по всему парку.
const (
	TriggerTypeMovement        = 1013 // Asset starts moving
	TriggerTypeInsideGeofence  = 1014 // Inside Geofence
	TriggerTypeEngineIdle      = 1019 // Vehicle Engine Idle
	TriggerTypeOutsideGeofence = 1020 // Outside Geofence
	TriggerTypeEngineOn        = 1021 // Asset Engine On
	TriggerTypeEngineOff       = 1022 // Asset Engine Off
	TriggerTypeHarshEvent      = 1023 // Harsh Event
	TriggerTypeFaultCode       = 1029 // Fault Code

	// Ниже — не сверено с документацией (DEV-1989 сверял только список выше).
	// Ничего из этого мы сейчас в Samsara не отправляем.
	TriggerTypeSpeedAbove       = 1001 // Превышение скорости
	TriggerTypeTemperatureAbove = 1033 // Температура выше порога
	TriggerTypeTemperatureBelow = 1034 // Температура ниже порога
	TriggerTypeHumidityAbove    = 1035 // Влажность выше порога
	TriggerTypeHumidityBelow    = 1036 // Влажность ниже порога
	TriggerTypeDoorOpen         = 1037 // Дверь открыта
)

// Alert Action Type IDs
const (
	ActionTypeWebhook = 4 // Отправить webhook
	ActionTypeEmail   = 1 // Отправить email
	ActionTypeSMS     = 2 // Отправить SMS
)

// AlertConfiguration - конфигурация алерта
type AlertConfiguration struct {
	ID          string         `json:"id,omitempty"`
	Name        string         `json:"name"`
	IsEnabled   bool           `json:"isEnabled"`
	Description string         `json:"description,omitempty"`
	Scope       AlertScope     `json:"scope"`
	Triggers    []AlertTrigger `json:"triggers"`
	Actions     []AlertAction  `json:"actions"`
	CreatedAt   string         `json:"createdAt,omitempty"`
	UpdatedAt   string         `json:"updatedAt,omitempty"`
}

// AlertScope - к каким транспортам применяется алерт
type AlertScope struct {
	All        bool     `json:"all,omitempty"`        // Все транспорты
	AssetIDs   []string `json:"assetIds,omitempty"`   // Конкретные ассеты
	VehicleIDs []string `json:"vehicleIds,omitempty"` // Конкретные транспорты
	TagIDs     []string `json:"tagIds,omitempty"`     // Транспорты с тегами
}

// AlertTrigger - условие срабатывания алерта
type AlertTrigger struct {
	TriggerTypeID int                    `json:"triggerTypeId"`
	TriggerParams map[string]interface{} `json:"triggerParams"`
}

// AlertAction - действие при срабатывании алерта
type AlertAction struct {
	ActionTypeID int                    `json:"actionTypeId"`
	ActionParams map[string]interface{} `json:"actionParams"`
}

type AlertConfigurationResponse struct {
	Data AlertConfiguration `json:"data"`
}

type AlertConfigurationListResponse struct {
	Data       []AlertConfiguration `json:"data"`
	Pagination Pagination           `json:"pagination,omitempty"`
}

// ============================================================================
// СТРУКТУРЫ ДЛЯ ВОДИТЕЛЕЙ И SAFETY SCORE
// ============================================================================

// SamsaraDriver - информация о водителе из Samsara
type SamsaraDriver struct {
	ID                     string            `json:"id"`
	Name                   string            `json:"name"`
	Username               string            `json:"username,omitempty"`
	Phone                  string            `json:"phone,omitempty"`
	LicenseNumber          string            `json:"licenseNumber,omitempty"`
	LicenseState           string            `json:"licenseState,omitempty"`
	ExternalIDs            map[string]string `json:"externalIds,omitempty"`
	DriverActivationStatus string            `json:"driverActivationStatus,omitempty"`
	CreatedAtTime          string            `json:"createdAtTime,omitempty"`
	UpdatedAtTime          string            `json:"updatedAtTime,omitempty"`
}

type DriverListResponse struct {
	Data       []SamsaraDriver `json:"data"`
	Pagination Pagination      `json:"pagination"`
}

type DriverResponse struct {
	Data SamsaraDriver `json:"data"`
}

// DriverSafetyScore - данные Safety Score водителя из Samsara
// Legacy API: GET /v1/fleet/drivers/{driverId}/safety/score?startMs=&endMs=
type DriverSafetyScore struct {
	SafetyScore               int    `json:"safetyScore"` // 0-100
	SafetyScoreRank           string `json:"safetyScoreRank,omitempty"`
	TotalTimeDrivenMs         int64  `json:"totalTimeDrivenMs"`
	TotalDistanceDrivenMeters int64  `json:"totalDistanceDrivenMeters"`
	CrashCount                int    `json:"crashCount"`
	HarshAccelCount           int    `json:"harshAccelCount"`
	HarshBrakingCount         int    `json:"harshBrakingCount"`
	HarshTurningCount         int    `json:"harshTurningCount"`
	TotalHarshEventCount      int    `json:"totalHarshEventCount"`
	TimeOverSpeedLimitMs      int64  `json:"timeOverSpeedLimitMs"`
}

// DriverSafetyScoreV2 - данные Safety Score из нового API Samsara
// API: GET /safety-scores/drivers?startTime=&endTime=&driverIds=
type DriverSafetyScoreV2 struct {
	DriverID              string                `json:"driverId"`
	DriverScore           int                   `json:"driverScore"` // 0-100
	DriveTimeMilliseconds int64                 `json:"driveTimeMilliseconds"`
	DriveDistanceMeters   int64                 `json:"driveDistanceMeters"`
	Behaviors             []SafetyScoreBehavior `json:"behaviors"`
	Speeding              []SafetyScoreSpeeding `json:"speeding"`
}

type SafetyScoreBehavior struct {
	BehaviorType string  `json:"behaviorType"`
	Count        int64   `json:"count"`
	ScoreImpact  float64 `json:"scoreImpact"`
}

type SafetyScoreSpeeding struct {
	SpeedingType         string  `json:"speedingType"`
	DurationMilliseconds int64   `json:"durationMilliseconds"`
	ScoreImpact          float64 `json:"scoreImpact"`
}

type DriverSafetyScoresResponse struct {
	Data       []DriverSafetyScoreV2 `json:"data"`
	Pagination Pagination            `json:"pagination"`
}

// ============================================================================
// СТРУКТУРЫ ДЛЯ ENGINE STATES / FAULT CODES (vehicle stats snapshot/feed)
// ============================================================================

// EngineStateValue — possible engine state values from Samsara.
// Snapshot returns this as `engineState.value`; feed may return historical samples
// under `engineStates: [{time, value}, ...]`.
type EngineStateValue string

const (
	EngineStateOn   EngineStateValue = "On"
	EngineStateOff  EngineStateValue = "Off"
	EngineStateIdle EngineStateValue = "Idle"
)

// EngineStateSample — one point-in-time engine state.
type EngineStateSample struct {
	Time  string           `json:"time"`
	Value EngineStateValue `json:"value"`
}

// J1939DiagnosticTroubleCode — single DTC entry inside faultCodes.j1939.
type J1939DiagnosticTroubleCode struct {
	SpnID             int    `json:"spnId"`
	SpnDescription    string `json:"spnDescription,omitempty"`
	FmiID             int    `json:"fmiId"`
	FmiDescription    string `json:"fmiDescription,omitempty"`
	OccurrenceCount   int    `json:"occurrenceCount"`
	MilStatus         int    `json:"milStatus"`
	TxID              int    `json:"txId"`
	SourceAddressName string `json:"sourceAddressName,omitempty"`
}

// J1939CheckEngineLights — dashboard indicator state.
type J1939CheckEngineLights struct {
	EmissionsIsOn bool `json:"emissionsIsOn"`
	ProtectIsOn   bool `json:"protectIsOn"`
	StopIsOn      bool `json:"stopIsOn"`
	WarningIsOn   bool `json:"warningIsOn"`
}

// J1939FaultData — j1939 sub-tree of faultCodes.
type J1939FaultData struct {
	CheckEngineLights      J1939CheckEngineLights       `json:"checkEngineLights"`
	DiagnosticTroubleCodes []J1939DiagnosticTroubleCode `json:"diagnosticTroubleCodes"`
}

// VehicleFaultCodes — snapshot value of faultCodes type.
type VehicleFaultCodes struct {
	J1939      J1939FaultData `json:"j1939"`
	CanBusType string         `json:"canBusType,omitempty"`
	Time       string         `json:"time"`
}

// VehicleStats — single vehicle entry from /fleet/vehicles/stats?types=...
// Snapshot uses singular EngineState/FaultCodes; historical/feed may have arrays
// under engineStates/faultCodesArr — handled via separate decoder if needed.
type VehicleStats struct {
	ID               string                 `json:"id"`
	Name             string                 `json:"name"`
	ExternalIDs      map[string]interface{} `json:"externalIds,omitempty"`
	EngineState      *EngineStateSample     `json:"engineState,omitempty"`
	EngineStates     []EngineStateSample    `json:"engineStates,omitempty"`
	FaultCodes       *VehicleFaultCodes     `json:"faultCodes,omitempty"`
	ObdEngineSeconds *struct {
		Time  string  `json:"time"`
		Value float64 `json:"value"`
	} `json:"obdEngineSeconds,omitempty"`
}

type VehicleStatsResponse struct {
	Data       []VehicleStats `json:"data"`
	Pagination Pagination     `json:"pagination"`
}

// ============================================================================
// СТРУКТУРЫ ДЛЯ HOS LOGS (Hours of Service)
// ============================================================================

// HOSStatusType — driver duty status. Values from Samsara docs.
type HOSStatusType string

const (
	HOSStatusDriving            HOSStatusType = "driving"
	HOSStatusOnDuty             HOSStatusType = "onDuty"
	HOSStatusOffDuty            HOSStatusType = "offDuty"
	HOSStatusSleeperBed         HOSStatusType = "sleeperBed"
	HOSStatusYardMove           HOSStatusType = "yardMove"
	HOSStatusPersonalConveyance HOSStatusType = "personalConveyance"
)

// HOSLogEntry — single HOS segment for a driver.
type HOSLogEntry struct {
	DriverID      string        `json:"driverId"`
	HosStatusType HOSStatusType `json:"hosStatusType"`
	LogStartMs    int64         `json:"logStartMs"`
	LogEndMs      int64         `json:"logEndMs"`
	GroupID       string        `json:"groupId,omitempty"`
	VehicleID     string        `json:"vehicleId,omitempty"`
	Location      string        `json:"location,omitempty"`
	CityState     string        `json:"cityState,omitempty"`
}

type HOSLogsResponse struct {
	Data       []HOSLogEntry `json:"data"`
	Pagination Pagination    `json:"pagination"`
}

// Client - основной клиент для работы с Samsara API
type Client struct {
	httpClient *http.Client
	host       string
	apiKey     string
}

// NewClient создаёт новый клиент Samsara с конфигурацией
func NewClient(cfg config.SamsaraConfig, apiKey string) (*Client, error) {
	if IsOff() {
		return nil, ErrOff
	}
	return &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second, Transport: modeTransport{}},
		host:       cfg.Host,
		apiKey:     apiKey,
	}, nil
}

// NewClientWithToken создаёт клиент только с API ключом (использует дефолтный хост)
func NewClientWithToken(apiKey string) (*Client, error) {
	if IsOff() {
		return nil, ErrOff
	}
	return &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second, Transport: modeTransport{}},
		host:       "https://api.samsara.com",
		apiKey:     apiKey,
	}, nil
}

// doRequest - вспомогательный метод для выполнения HTTP запросов
func (c *Client) doRequest(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.host+path, body)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		defer resp.Body.Close()
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, &AuthError{
			StatusCode: resp.StatusCode,
			Body:       string(bodyBytes),
			RequestID:  resp.Header.Get("X-Request-Id"),
		}
	}

	if resp.StatusCode == http.StatusNotFound {
		defer resp.Body.Close()
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("%w: API request failed with status 404: %s", ErrNotFound, string(bodyBytes))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	return resp, nil
}

// ListVehicles получает список всех транспортных средств
func (c *Client) ListVehicles(ctx context.Context) (vehicles []VehicleInfo, err error) {
	path := "/fleet/vehicles"
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var listResponse VehicleListResponse
	if err := json.NewDecoder(resp.Body).Decode(&listResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return listResponse.Data, nil
}

// GetAllVehicles проходит все страницы /fleet/vehicles.
// ListVehicles читает только первую страницу и оставлен как есть ради существующих
// вызывающих; для парка больше одной страницы нужен этот метод.
func (c *Client) GetAllVehicles(ctx context.Context) ([]VehicleInfo, error) {
	var all []VehicleInfo
	cursor := ""

	for {
		page, err := c.listVehiclesPage(ctx, cursor)
		if err != nil {
			return nil, err
		}

		all = append(all, page.Data...)

		if !page.Pagination.HasNextPage || page.Pagination.EndCursor == "" {
			return all, nil
		}
		cursor = page.Pagination.EndCursor
	}
}

func (c *Client) listVehiclesPage(ctx context.Context, cursor string) (result *VehicleListResponse, err error) {
	path := "/fleet/vehicles"
	if cursor != "" {
		path = fmt.Sprintf("%s?after=%s", path, url.QueryEscape(cursor))
	}

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var listResponse VehicleListResponse
	if decodeErr := json.NewDecoder(resp.Body).Decode(&listResponse); decodeErr != nil {
		return nil, fmt.Errorf("failed to decode response: %w", decodeErr)
	}

	return &listResponse, nil
}

// GetVehiclesStats получает GPS статистику для указанных транспортов (по Samsara ID, НЕ по VIN!)
func (c *Client) GetVehiclesStats(ctx context.Context, vehicleIDs []int64) (locations []VehicleLocation, err error) {
	if len(vehicleIDs) == 0 {
		return []VehicleLocation{}, nil
	}

	var stringIDs []string
	for _, id := range vehicleIDs {
		stringIDs = append(stringIDs, strconv.FormatInt(id, 10))
	}
	idsParam := strings.Join(stringIDs, ",")

	path := fmt.Sprintf("/fleet/vehicles/stats?types=gps&vehicleIds=%s", idsParam)

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var locationResponse VehicleLocationResponse
	if err := json.NewDecoder(resp.Body).Decode(&locationResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return locationResponse.Data, nil
}

// GetVehicleCoordinates получает текущие координаты транспорта (по Samsara ID, НЕ по VIN!)
func (c *Client) GetVehicleCoordinates(ctx context.Context, vehicleID int64) (locations *VehicleLocation, err error) {
	path := fmt.Sprintf("/fleet/vehicles/%d/locations", vehicleID)
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var locationResponse VehicleLocation
	if err := json.NewDecoder(resp.Body).Decode(&locationResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &locationResponse, nil
}

// GetVehicleByVIN находит транспорт по VIN номеру (возвращает Samsara ID в поле ID)
func (c *Client) GetVehicleByVIN(ctx context.Context, vin string) (vehicle *VehicleInfo, err error) {
	if vin == "" {
		return nil, fmt.Errorf("VIN cannot be empty")
	}

	path := fmt.Sprintf("/fleet/vehicles?vin=%s", vin)

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var vehicleInfo VehicleInfo
	if err := json.NewDecoder(resp.Body).Decode(&vehicleInfo); err != nil {
		return nil, fmt.Errorf("failed to decode response for VIN '%s': %w", vin, err)
	}

	return &vehicleInfo, nil
}

// GetAllVehiclesLocations получает текущее местоположение всех транспортов
func (c *Client) GetAllVehiclesLocations(ctx context.Context) ([]VehicleLocation, error) {
	path := "/fleet/vehicles/locations"

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get all vehicles locations: %w", err)
	}
	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {

		}
	}(resp.Body)

	var response VehicleLocationResponse
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("failed to decode vehicles locations response: %w", err)
	}

	return response.Data, nil
}

// GetAllVehiclesLocationsWithTime получает местоположения транспортов за период времени
func (c *Client) GetAllVehiclesLocationsWithTime(ctx context.Context, startTime, endTime time.Time) ([]VehicleLocation, error) {
	startTimeStr := startTime.Format(time.RFC3339)
	endTimeStr := endTime.Format(time.RFC3339)

	path := fmt.Sprintf("/fleet/vehicles/locations?startTime=%s&endTime=%s", startTimeStr, endTimeStr)

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get vehicles locations with time filter: %w", err)
	}

	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {

		}
	}(resp.Body)

	var response VehicleLocationResponse
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("failed to decode vehicles locations response: %w", err)
	}

	return response.Data, nil
}

// Типы статистики позиционного запроса. Одометр едет тем же запросом, что и
// GPS: отдельный опрос стоил бы второй сети на компанию за тик и разъехался бы
// по времени с позицией (DEV-2251). Уровни топлива и DEF едут там же по той же
// причине — они поля уже выполняемого запроса, а не отдельный алерт (DEV-2006).
const (
	StatTypeGPS                  = "gps"
	StatTypeFuelPercents         = "fuelPercents"
	StatTypeDefFluidMilliPercent = "defLevelMilliPercent"
	StatTypeObdOdometerMeters    = "obdOdometerMeters"
	StatTypeGpsOdometerMeters    = "gpsOdometerMeters"
)

// DefaultLocationStatTypes — набор для вызывающих, которые не решают состав
// сами. Совпадает с тем, что запрашивалось до DEV-2006, чтобы их поведение не
// поменялось.
func DefaultLocationStatTypes() []string {
	return []string{StatTypeGPS, StatTypeFuelPercents, StatTypeObdOdometerMeters, StatTypeGpsOdometerMeters}
}

// statTypesParam собирает значение параметра types, подставляя набор по
// умолчанию для пустого списка — пустой types Samsara отвергает.
func statTypesParam(types []string) string {
	if len(types) == 0 {
		types = DefaultLocationStatTypes()
	}
	return strings.Join(types, ",")
}

// GetAllVehiclesStats получает статистику для ВСЕХ транспортных средств сразу
// в наборе типов по умолчанию.
func (c *Client) GetAllVehiclesStats(ctx context.Context) ([]VehicleLocation, error) {
	return c.GetAllVehiclesStatsWithTypes(ctx, nil)
}

// GetAllVehiclesStatsWithTypes — то же самое, но состав types задаёт
// вызывающий: тенант платит только за те величины, которые включил.
func (c *Client) GetAllVehiclesStatsWithTypes(ctx context.Context, types []string) ([]VehicleLocation, error) {
	return c.GetVehiclesStatsWithTypes(ctx, types, nil)
}

// GetVehiclesStatsWithTypes — то же самое для выбранных машин (Samsara ID);
// пустой vehicleIDs — весь парк. Одна машина = один запрос (DEV-4313).
func (c *Client) GetVehiclesStatsWithTypes(ctx context.Context, types []string, vehicleIDs []string) ([]VehicleLocation, error) {
	path := "/fleet/vehicles/stats?types=" + statTypesParam(types)
	if len(vehicleIDs) > 0 {
		path += "&vehicleIds=" + strings.Join(vehicleIDs, ",")
	}

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var locationResponse VehicleLocationResponse
	if err := json.NewDecoder(resp.Body).Decode(&locationResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return locationResponse.Data, nil
}

// VehicleStatsFeedResult holds the feed response with cursor for next call.
type VehicleStatsFeedResult struct {
	Data      []VehicleLocation
	EndCursor string
	HasMore   bool
}

// GetVehicleStatsFeed follows a feed of vehicle GPS stats.
// First call (cursor=""): returns most recent stats for all vehicles + endCursor.
// Subsequent calls (cursor=endCursor): returns only changes since last call.
// Returns all pages in one call by following pagination automatically.
func (c *Client) GetVehicleStatsFeed(ctx context.Context, cursor string) (*VehicleStatsFeedResult, error) {
	return c.GetVehicleStatsFeedWithTypes(ctx, cursor, nil)
}

// MaxStatsFeedPagesPerCall caps how many feed pages one call follows. On a
// live fleet hasNextPage stays true for hours, so an uncapped loop held every
// GPS point in memory until Samsara answered 429 and the whole sweep was
// discarded. The caller stores EndCursor and continues on its next tick.
const MaxStatsFeedPagesPerCall = 20

// GetVehicleStatsFeedWithTypes — фид с составом types от вызывающего. Курсор
// привязан к составу: сменил набор — начинай с пустого курсора.
// Follows at most MaxStatsFeedPagesPerCall pages; HasMore says the feed has
// pages past EndCursor. A request error after at least one page returns the
// pages collected so far together with the error, so the caller can keep
// EndCursor instead of losing the sweep.
func (c *Client) GetVehicleStatsFeedWithTypes(ctx context.Context, cursor string, types []string) (*VehicleStatsFeedResult, error) {
	result := &VehicleStatsFeedResult{EndCursor: cursor}

	for pages := 0; pages < MaxStatsFeedPagesPerCall; pages++ {
		page, err := c.fetchStatsFeedPage(ctx, result.EndCursor, types)
		if err != nil {
			if pages == 0 {
				return nil, err
			}
			return result, err
		}

		result.Data = append(result.Data, page.Data...)
		result.EndCursor = page.Pagination.EndCursor
		result.HasMore = page.Pagination.HasNextPage && page.Pagination.EndCursor != ""

		if !result.HasMore {
			break
		}
	}

	return result, nil
}

// fetchStatsFeedPage fetches a single page of the gps/fuel stats feed.
// Feed returns gps as array (not single object like snapshot), so we parse
// with VehicleLocationFeedResponse and convert to VehicleLocationResponse.
func (c *Client) fetchStatsFeedPage(ctx context.Context, cursor string, types []string) (*VehicleLocationResponse, error) {
	path := "/fleet/vehicles/stats/feed?types=" + statTypesParam(types)
	if cursor != "" {
		path += "&after=" + cursor
	}

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get vehicle stats feed page: %w", err)
	}
	defer resp.Body.Close()

	var feedResponse VehicleLocationFeedResponse
	if err := json.NewDecoder(resp.Body).Decode(&feedResponse); err != nil {
		return nil, fmt.Errorf("failed to decode feed response: %w", err)
	}

	// Convert feed format (gps array) to standard format.
	// Each GPS point becomes a separate VehicleLocation entry
	// so all points are saved to ClickHouse for smooth route rendering.
	result := &VehicleLocationResponse{
		Pagination: feedResponse.Pagination,
	}
	for _, v := range feedResponse.Data {
		// Take latest fuel percent reading for this vehicle
		var fuelPercent *FuelPercent
		if len(v.FuelPercents) > 0 {
			fp := v.FuelPercents[len(v.FuelPercents)-1]
			fuelPercent = &fp
		}

		// Latest DEF reading for this vehicle, same rule as fuel.
		var defFluid *DefFluidSample
		if len(v.DefFluidMilliPercent) > 0 {
			df := v.DefFluidMilliPercent[len(v.DefFluidMilliPercent)-1]
			defFluid = &df
		}

		obd := lastOdometerSample(v.ObdOdometerMeters)
		gpsOdo := lastOdometerSample(v.GpsOdometerMeters)

		// A truck parked in a yard reports an odometer without a fresh GPS point.
		// Dropping the whole vehicle here used to lose that reading; emit one
		// entry with a nil Gps instead — position consumers already skip those
		// (DEV-2251).
		if len(v.Gps) == 0 {
			if obd == nil && gpsOdo == nil {
				continue
			}
			result.Data = append(result.Data, VehicleLocation{
				ID:                   v.ID,
				Name:                 v.Name,
				ExternalIDs:          v.ExternalIDs,
				FuelPercents:         fuelPercent,
				DefFluidMilliPercent: defFluid,
				ObdOdometerMeters:    obd,
				GpsOdometerMeters:    gpsOdo,
			})
			continue
		}

		for i := range v.Gps {
			gps := v.Gps[i]
			result.Data = append(result.Data, VehicleLocation{
				ID:                   v.ID,
				Name:                 v.Name,
				ExternalIDs:          v.ExternalIDs,
				Gps:                  &gps,
				FuelPercents:         fuelPercent,
				DefFluidMilliPercent: defFluid,
				ObdOdometerMeters:    obd,
				GpsOdometerMeters:    gpsOdo,
			})
		}
	}

	return result, nil
}

// lastOdometerSample returns the newest reading of a feed window, or nil when
// the window is empty. The feed is chronological, so the tail is the newest.
func lastOdometerSample(samples []OdometerSample) *OdometerSample {
	if len(samples) == 0 {
		return nil
	}
	s := samples[len(samples)-1]
	return &s
}

// ============================================================================
// МЕТОДЫ ДЛЯ ENGINE STATES / FAULT CODES / HOS
// ============================================================================

// GetVehicleStatsSnapshot returns the latest snapshot of requested stat types
// for all vehicles (or filtered by vehicleIDs). types example: ["engineStates","faultCodes"].
// Use this for periodic reconciliation alongside webhooks (poll fallback).
func (c *Client) GetVehicleStatsSnapshot(ctx context.Context, types []string, vehicleIDs []string) ([]VehicleStats, error) {
	if len(types) == 0 {
		return nil, fmt.Errorf("types cannot be empty")
	}

	path := "/fleet/vehicles/stats?types=" + strings.Join(types, ",")
	if len(vehicleIDs) > 0 {
		path += "&vehicleIds=" + strings.Join(vehicleIDs, ",")
	}

	var allData []VehicleStats
	cursor := ""
	for {
		page, err := c.fetchVehicleStatsPage(ctx, path, cursor)
		if err != nil {
			return nil, err
		}
		allData = append(allData, page.Data...)
		if !page.Pagination.HasNextPage || page.Pagination.EndCursor == "" {
			break
		}
		cursor = page.Pagination.EndCursor
	}
	return allData, nil
}

func (c *Client) fetchVehicleStatsPage(ctx context.Context, basePath, cursor string) (*VehicleStatsResponse, error) {
	path := basePath
	if cursor != "" {
		sep := "&"
		if !strings.Contains(path, "?") {
			sep = "?"
		}
		path += sep + "after=" + cursor
	}

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get vehicle stats page: %w", err)
	}
	defer resp.Body.Close()

	var statsResponse VehicleStatsResponse
	if err := json.NewDecoder(resp.Body).Decode(&statsResponse); err != nil {
		return nil, fmt.Errorf("failed to decode vehicle stats response: %w", err)
	}
	return &statsResponse, nil
}

// GetHOSLogs returns Hours-of-Service segments for the given drivers within
// the time window. Pages through all results in one call.
// Requires the API token to have the HOS license/scope; otherwise Samsara
// responds with 403 "No access to required licenses".
func (c *Client) GetHOSLogs(ctx context.Context, driverIDs []string, startTime, endTime time.Time) ([]HOSLogEntry, error) {
	startStr := startTime.UTC().Format(time.RFC3339)
	endStr := endTime.UTC().Format(time.RFC3339)

	basePath := fmt.Sprintf("/fleet/hos/logs?startTime=%s&endTime=%s", startStr, endStr)
	if len(driverIDs) > 0 {
		basePath += "&driverIds=" + strings.Join(driverIDs, ",")
	}

	var allData []HOSLogEntry
	cursor := ""
	for {
		path := basePath
		if cursor != "" {
			path += "&after=" + cursor
		}

		resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to get HOS logs: %w", err)
		}

		var hosResponse HOSLogsResponse
		if decodeErr := json.NewDecoder(resp.Body).Decode(&hosResponse); decodeErr != nil {
			resp.Body.Close()
			return nil, fmt.Errorf("failed to decode HOS logs response: %w", decodeErr)
		}
		resp.Body.Close()

		allData = append(allData, hosResponse.Data...)
		if !hosResponse.Pagination.HasNextPage || hosResponse.Pagination.EndCursor == "" {
			break
		}
		cursor = hosResponse.Pagination.EndCursor
	}
	return allData, nil
}

// VerifyWebhookSignature checks an incoming Samsara webhook payload against
// the secretKey returned by CreateWebhook. Samsara signs the body with
// HMAC-SHA256 keyed by the secret. The signatureHeader is the raw header value
// (currently "X-Samsara-Signature" — Samsara may include a "v1=" prefix).
// Returns true on match, false otherwise. Constant-time compare.
//
// Deprecated: use VerifyWebhookDelivery, the scheme Samsara documents.
func VerifyWebhookSignature(body []byte, secretKey, signatureHeader string) bool {
	if secretKey == "" || signatureHeader == "" {
		return false
	}
	provided := signatureHeader
	if idx := strings.Index(provided, "="); idx >= 0 && idx < len(provided)-1 {
		// Strip prefix like "v1=" or "sha256=".
		provided = provided[idx+1:]
	}

	mac := hmac.New(sha256.New, []byte(secretKey))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))

	return hmac.Equal([]byte(strings.ToLower(provided)), []byte(expected))
}

// VerifyWebhookDelivery checks a delivery the way
// https://developers.samsara.com/docs/webhooks describes: HMAC-SHA256 keyed by
// the base64-decoded secret over "v1:<timestamp>:<body>", sent as "v1=<hex>".
// timestamp and signature are the raw X-Samsara-Timestamp and
// X-Samsara-Signature headers.
func VerifyWebhookDelivery(body []byte, secretKey, timestamp, signature string) bool {
	if secretKey == "" || timestamp == "" || signature == "" {
		return false
	}
	key, err := base64.StdEncoding.DecodeString(secretKey)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("v1:" + timestamp + ":"))
	mac.Write(body)
	expected := "v1=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(signature), []byte(expected))
}

// ============================================================================
// МЕТОДЫ ДЛЯ РАБОТЫ С ТЕМПЕРАТУРНЫМИ ДАТЧИКАМИ
// ============================================================================

// GetSensors получает список всех датчиков
func (c *Client) GetSensors(ctx context.Context) ([]SensorInfo, error) {
	path := "/v1/sensors"
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get sensors: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var response SensorListResponse
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return response.Sensors, nil
}

// GetSensorTemperature получает текущую температуру для указанных датчиков
func (c *Client) GetSensorTemperature(ctx context.Context, sensorIDs []int64) ([]TemperatureData, error) {
	if len(sensorIDs) == 0 {
		return nil, fmt.Errorf("sensor IDs cannot be empty")
	}

	// Legacy API использует другой формат
	body := map[string]interface{}{
		"sensors": sensorIDs,
	}

	jsonBody, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.host+"/v1/sensors/temperature", strings.NewReader(string(jsonBody)))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var response TemperatureResponse
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return response.Sensors, nil
}

// GetSensorHumidity получает текущую влажность для указанных датчиков
func (c *Client) GetSensorHumidity(ctx context.Context, sensorIDs []int64) ([]HumidityData, error) {
	if len(sensorIDs) == 0 {
		return nil, fmt.Errorf("sensor IDs cannot be empty")
	}

	body := map[string]interface{}{
		"sensors": sensorIDs,
	}

	jsonBody, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.host+"/v1/sensors/humidity", strings.NewReader(string(jsonBody)))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var response HumidityResponse
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return response.Sensors, nil
}

// GetSensorHistory получает исторические данные датчиков за период
func (c *Client) GetSensorHistory(ctx context.Context, sensorID int64, startTime, endTime time.Time, field string) (*SensorHistoryData, error) {
	body := map[string]interface{}{
		"series": []map[string]interface{}{
			{
				"widgetId": sensorID,
				"field":    field, // "ambientTemperature", "probeTemperature", "humidity"
			},
		},
		"startMs":     startTime.UnixMilli(),
		"endMs":       endTime.UnixMilli(),
		"stepMs":      60000, // 1 minute resolution
		"fillMissing": "null",
	}

	jsonBody, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.host+"/v1/sensors/history", strings.NewReader(string(jsonBody)))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var response struct {
		Results []SensorHistoryData `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	if len(response.Results) > 0 {
		return &response.Results[0], nil
	}

	return nil, fmt.Errorf("no history data found")
}

// ConvertMilliCelsiusToFahrenheit конвертирует милли-Цельсии в Фаренгейты
func ConvertMilliCelsiusToFahrenheit(milliC int) float64 {
	celsius := float64(milliC) / 1000.0
	return (celsius * 9.0 / 5.0) + 32.0
}

// ConvertMilliCelsiusToCelsius конвертирует милли-Цельсии в Цельсии
func ConvertMilliCelsiusToCelsius(milliC int) float64 {
	return float64(milliC) / 1000.0
}

// ============================================================================
// МЕТОДЫ ДЛЯ РАБОТЫ С ГЕОЗОНАМИ (ADDRESSES/GEOFENCES)
// ============================================================================

// CreateAddress создаёт новый адрес с геозоной
func (c *Client) CreateAddress(ctx context.Context, address Address) (*Address, error) {
	body, err := json.Marshal(address)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal address: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.host+"/addresses", strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var addressResponse AddressResponse
	if err := json.NewDecoder(resp.Body).Decode(&addressResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &addressResponse.Data, nil
}

// GetAddress получает адрес по ID или external ID
func (c *Client) GetAddress(ctx context.Context, addressID string) (*Address, error) {
	path := fmt.Sprintf("/addresses/%s", addressID)
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var addressResponse AddressResponse
	if err := json.NewDecoder(resp.Body).Decode(&addressResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &addressResponse.Data, nil
}

// ListAddresses получает список всех адресов с пагинацией
func (c *Client) ListAddresses(ctx context.Context, cursor string) (*AddressListResponse, error) {
	path := "/addresses"
	if cursor != "" {
		path = fmt.Sprintf("%s?after=%s", path, cursor)
	}

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var listResponse AddressListResponse
	if err := json.NewDecoder(resp.Body).Decode(&listResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &listResponse, nil
}

// UpdateAddress обновляет существующий адрес
func (c *Client) UpdateAddress(ctx context.Context, addressID string, updates map[string]interface{}) (*Address, error) {
	bodyBytes, err := json.Marshal(updates)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal updates: %w", err)
	}

	path := fmt.Sprintf("/addresses/%s", addressID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, c.host+path, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var addressResponse AddressResponse
	if err := json.NewDecoder(resp.Body).Decode(&addressResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &addressResponse.Data, nil
}

// DeleteAddress удаляет адрес по ID
func (c *Client) DeleteAddress(ctx context.Context, addressID string) error {
	path := fmt.Sprintf("/addresses/%s", addressID)
	resp, err := c.doRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	return nil
}

// CreateCircularGeofence создаёт круговую геозону с указанным радиусом
func (c *Client) CreateCircularGeofence(ctx context.Context, name, formattedAddress string, radiusMeters int, lat, lon float64) (*Address, error) {
	address := Address{
		Name:             name,
		FormattedAddress: formattedAddress,
		Geofence: Geofence{
			Circle: &CircleGeofence{
				RadiusMeters: radiusMeters,
			},
		},
	}

	// Добавляем координаты если указаны (только для круговых геозон)
	if lat != 0 && lon != 0 {
		address.Latitude = lat
		address.Longitude = lon
	}

	return c.CreateAddress(ctx, address)
}

// CreatePolygonalGeofence создаёт полигональную геозону
func (c *Client) CreatePolygonalGeofence(ctx context.Context, name, formattedAddress string, vertices []PolygonVertex) (*Address, error) {
	if len(vertices) < 3 {
		return nil, fmt.Errorf("polygon must have at least 3 vertices")
	}

	address := Address{
		Name:             name,
		FormattedAddress: formattedAddress,
		Geofence: Geofence{
			Polygon: &PolygonGeofence{
				Vertices: vertices,
			},
		},
	}

	return c.CreateAddress(ctx, address)
}

// GetAllAddresses получает ВСЕ адреса без пагинации (удобный helper)
func (c *Client) GetAllAddresses(ctx context.Context) ([]Address, error) {
	var allAddresses []Address
	cursor := ""

	for {
		response, err := c.ListAddresses(ctx, cursor)
		if err != nil {
			return nil, err
		}

		allAddresses = append(allAddresses, response.Data...)

		if !response.Pagination.HasNextPage {
			break
		}

		cursor = response.Pagination.EndCursor
	}

	return allAddresses, nil
}

// CreateWebhook создаёт новую webhook подписку в Samsara
func (c *Client) CreateWebhook(ctx context.Context, webhook WebhookDefinition) (*WebhookDefinition, error) {
	if webhook.Version == "" {
		webhook.Version = "2018-01-01"
	}

	body, err := json.Marshal(webhook)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal webhook: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.host+"/webhooks", strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	// Читаем тело ответа целиком
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	// Попытка 1: Пробуем декодировать как обертку {"data": ...}
	var wrapper WebhookResponse
	if err := json.Unmarshal(respBody, &wrapper); err == nil && wrapper.Data.ID != "" {
		return &wrapper.Data, nil
	}

	// Попытка 2: Пробуем декодировать как прямой объект {...}
	var direct WebhookDefinition
	if err := json.Unmarshal(respBody, &direct); err == nil && direct.ID != "" {
		return &direct, nil
	}

	// Если не получилось найти ID
	return nil, fmt.Errorf("webhook created but failed to parse ID. Response: %s", string(respBody))
}

// ListWebhooks получает список всех webhook с пагинацией
func (c *Client) ListWebhooks(ctx context.Context, cursor string) (*WebhookListResponse, error) {
	path := "/webhooks"
	if cursor != "" {
		path = fmt.Sprintf("%s?after=%s", path, cursor)
	}

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var listResponse WebhookListResponse
	if err := json.NewDecoder(resp.Body).Decode(&listResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &listResponse, nil
}

// GetWebhook получает webhook по ID
func (c *Client) GetWebhook(ctx context.Context, webhookID string) (*WebhookDefinition, error) {
	path := fmt.Sprintf("/webhooks/%s", webhookID)
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var webhookResponse WebhookResponse
	if err := json.NewDecoder(resp.Body).Decode(&webhookResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &webhookResponse.Data, nil
}

// UpdateWebhook обновляет существующий webhook
func (c *Client) UpdateWebhook(ctx context.Context, webhookID string, updates map[string]interface{}) (*WebhookDefinition, error) {
	bodyBytes, err := json.Marshal(updates)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal updates: %w", err)
	}

	path := fmt.Sprintf("/webhooks/%s", webhookID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, c.host+path, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var webhookResponse WebhookResponse
	if err := json.NewDecoder(resp.Body).Decode(&webhookResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &webhookResponse.Data, nil
}

// DeleteWebhook удаляет webhook по ID
func (c *Client) DeleteWebhook(ctx context.Context, webhookID string) error {
	path := fmt.Sprintf("/webhooks/%s", webhookID)
	resp, err := c.doRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	return nil
}

// CreateGeofenceWebhook создаёт webhook для событий геозон (helper)
func (c *Client) CreateGeofenceWebhook(ctx context.Context, name, url string, customHeaders []WebhookCustomHeader) (*WebhookDefinition, error) {
	webhook := WebhookDefinition{
		Name:    name,
		URL:     url,
		Version: "2018-01-01",
		EventTypes: []string{
			"GeofenceEntry",
			"GeofenceExit",
		},
		CustomHeaders: customHeaders,
		Enabled:       true,
	}

	return c.CreateWebhook(ctx, webhook)
}

// CreateAlertConfiguration создаёт новую конфигурацию алерта
func (c *Client) CreateAlertConfiguration(ctx context.Context, config AlertConfiguration) (*AlertConfiguration, error) {
	body, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal alert configuration: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.host+alertConfigurationsPath, strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var alertResponse AlertConfigurationResponse
	if err := json.NewDecoder(resp.Body).Decode(&alertResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &alertResponse.Data, nil
}

// GetAlertConfiguration returns one alert configuration, or ErrNotFound. Samsara
// has no route with the id in the path: one configuration is read with the ids
// filter of the list.
func (c *Client) GetAlertConfiguration(ctx context.Context, alertID string) (*AlertConfiguration, error) {
	if alertID == "" {
		return nil, errors.New("samsara: alert configuration id is empty")
	}
	page, err := c.listAlertConfigurations(ctx, url.Values{"ids": {alertID}, "status": {"all"}})
	if err != nil {
		return nil, err
	}
	for i := range page.Data {
		if page.Data[i].ID == alertID {
			return &page.Data[i], nil
		}
	}
	return nil, fmt.Errorf("%w: alert configuration %s", ErrNotFound, alertID)
}

// UpdateAlertConfiguration обновляет существующую конфигурацию алерта. Like
// DeleteAlertConfiguration, it refuses an alert that is not only the caller's.
func (c *Client) UpdateAlertConfiguration(ctx context.Context, alert AlertConfiguration, ownWebhookIDs []string, updates map[string]interface{}) (*AlertConfiguration, error) {
	if err := alert.checkOwned(ownWebhookIDs); err != nil {
		return nil, err
	}
	// Samsara reads the id from the body, not from the path.
	payload := maps.Clone(updates)
	if payload == nil {
		payload = map[string]interface{}{}
	}
	payload["id"] = alert.ID
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal updates: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, c.host+alertConfigurationsPath, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API request failed with status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var alertResponse AlertConfigurationResponse
	if err := json.NewDecoder(resp.Body).Decode(&alertResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &alertResponse.Data, nil
}

// ErrAlertNotOwned is returned, before any request, for a change or a delete of an
// alert that does not send only to the caller's own webhooks.
var ErrAlertNotOwned = errors.New("samsara: alert configuration does not belong to the caller")

// WebhookIDs lists the webhooks the alert sends to. The alert may do more than
// that: use SendsOnlyTo to decide whose it is.
func (a AlertConfiguration) WebhookIDs() []string {
	var out []string
	for _, action := range a.Actions {
		ids, _ := action.webhookIDs()
		out = append(out, ids...)
	}
	return out
}

// SendsOnlyTo reports whether everything the alert does is known and goes to
// webhookIDs: every action is a webhook action with a well-formed, non-empty list
// of ids, and every id is in webhookIDs. Anything else, such as an e-mail action
// added in the dashboard or an action this client does not know, makes it false.
func (a AlertConfiguration) SendsOnlyTo(webhookIDs []string) bool {
	for _, action := range a.Actions {
		ids, ok := action.webhookIDs()
		if !ok {
			return false
		}
		for _, id := range ids {
			if !slices.Contains(webhookIDs, id) {
				return false
			}
		}
	}
	return len(a.Actions) > 0
}

func (a AlertConfiguration) checkOwned(ownWebhookIDs []string) error {
	if a.ID == "" {
		return errors.New("samsara: alert configuration id is empty")
	}
	if !a.SendsOnlyTo(ownWebhookIDs) {
		return fmt.Errorf("%w: %s", ErrAlertNotOwned, a.ID)
	}
	return nil
}

// webhookIDs returns the ids of a webhook action, or false when the action is of
// another type or its list is missing, empty or malformed.
func (a AlertAction) webhookIDs() ([]string, bool) {
	webhooks, ok := a.ActionParams["webhooks"].(map[string]interface{})
	if !ok || a.ActionTypeID != ActionTypeWebhook {
		return nil, false
	}
	var ids []string
	switch list := webhooks["webhookIds"].(type) {
	case []string: // built in Go
		ids = list
	case []interface{}: // read from JSON
		for _, raw := range list {
			id, _ := raw.(string) // not a text: empty, refused below
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 || slices.Contains(ids, "") {
		return nil, false
	}
	return ids, true
}

// DeleteAlertConfiguration deletes an alert, as read from the account, that sends
// only to ownWebhookIDs: the webhooks this caller registered itself. Any other
// alert is refused with ErrAlertNotOwned. A name does not prove ownership: the
// account's own alerts and those of another installation that uses the same API
// key are in the same list.
//
// An alert that is already gone is not an error. Samsara answers 404 for that and
// for a wrong address alike, so after a 404 the list is read to tell them apart.
func (c *Client) DeleteAlertConfiguration(ctx context.Context, alert AlertConfiguration, ownWebhookIDs []string) error {
	if err := alert.checkOwned(ownWebhookIDs); err != nil {
		return err
	}

	resp, err := c.doRequest(ctx, http.MethodDelete, alertConfigurationsPath+"?"+url.Values{"id": {alert.ID}}.Encode(), nil)
	if err == nil {
		return resp.Body.Close()
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}

	all, listErr := c.allAlertConfigurations(ctx, url.Values{"status": {"all"}})
	if listErr != nil {
		return fmt.Errorf("delete alert configuration %s: answered 404, and the list to confirm it failed: %v", alert.ID, listErr)
	}
	for i := range all {
		if all[i].ID == alert.ID {
			return fmt.Errorf("delete alert configuration %s: answered 404 but it is still in the account", alert.ID)
		}
	}
	return nil
}

// alertConfigurationsPath is the one route for all alert configuration calls.
const alertConfigurationsPath = "/alerts/configurations"

// ListAlertConfigurations возвращает одну страницу конфигураций алертов.
// cursor — pagination.endCursor из предыдущего ответа; пустая строка = первая страница.
func (c *Client) ListAlertConfigurations(ctx context.Context, cursor string) (*AlertConfigurationListResponse, error) {
	query := url.Values{}
	if cursor != "" {
		query.Set("after", cursor)
	}
	return c.listAlertConfigurations(ctx, query)
}

func (c *Client) listAlertConfigurations(ctx context.Context, query url.Values) (result *AlertConfigurationListResponse, err error) {
	path := alertConfigurationsPath
	if len(query) > 0 {
		path += "?" + query.Encode()
	}

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var listResponse AlertConfigurationListResponse
	if decodeErr := json.NewDecoder(resp.Body).Decode(&listResponse); decodeErr != nil {
		return nil, fmt.Errorf("failed to decode response: %w", decodeErr)
	}

	return &listResponse, nil
}

// GetAllAlertConfigurations проходит все страницы и возвращает конфигурации целиком.
func (c *Client) GetAllAlertConfigurations(ctx context.Context) ([]AlertConfiguration, error) {
	return c.allAlertConfigurations(ctx, url.Values{})
}

func (c *Client) allAlertConfigurations(ctx context.Context, query url.Values) ([]AlertConfiguration, error) {
	var all []AlertConfiguration
	for {
		page, err := c.listAlertConfigurations(ctx, query)
		if err != nil {
			return nil, err
		}

		all = append(all, page.Data...)

		if !page.Pagination.HasNextPage || page.Pagination.EndCursor == "" {
			return all, nil
		}
		query.Set("after", page.Pagination.EndCursor)
	}
}

// CreateGeofenceAlert создаёт алерт для входа/выхода из геозоны
func (c *Client) CreateGeofenceAlert(ctx context.Context, name string, addressID string, webhookID string, onEntry bool, applyToAll bool) (*AlertConfiguration, error) {
	triggerTypeID := TriggerTypeInsideGeofence
	if !onEntry {
		triggerTypeID = TriggerTypeOutsideGeofence
	}

	triggerParams := map[string]interface{}{
		"geofence": map[string]interface{}{
			"addressIds": []string{addressID},
		},
	}

	actionParams := map[string]interface{}{
		"webhooks": map[string]interface{}{
			"webhookIds":  []string{webhookID},
			"payloadType": "enriched",
		},
	}

	config := AlertConfiguration{
		Name:      name,
		IsEnabled: true,
		Scope: AlertScope{
			All: applyToAll,
		},
		Triggers: []AlertTrigger{
			{
				TriggerTypeID: triggerTypeID,
				TriggerParams: triggerParams,
			},
		},
		Actions: []AlertAction{
			{
				ActionTypeID: ActionTypeWebhook,
				ActionParams: actionParams,
			},
		},
	}

	return c.CreateAlertConfiguration(ctx, config)
}

// CreateGeofenceAlertWithDuration создаёт алерт с задержкой (например, в геозоне больше 10 минут)
func (c *Client) CreateGeofenceAlertWithDuration(ctx context.Context, name string, addressID string, webhookID string, onEntry bool, durationMs int64, applyToAll bool) (*AlertConfiguration, error) {
	triggerTypeID := TriggerTypeInsideGeofence
	if !onEntry {
		triggerTypeID = TriggerTypeOutsideGeofence
	}

	triggerParams := map[string]interface{}{
		"geofence": map[string]interface{}{
			"addressIds":              []string{addressID},
			"minDurationMilliseconds": durationMs,
		},
	}

	actionParams := map[string]interface{}{
		"webhooks": map[string]interface{}{
			"webhookIds":  []string{webhookID},
			"payloadType": "enriched",
		},
	}

	config := AlertConfiguration{
		Name:      name,
		IsEnabled: true,
		Scope: AlertScope{
			All: applyToAll,
		},
		Triggers: []AlertTrigger{
			{
				TriggerTypeID: triggerTypeID,
				TriggerParams: triggerParams,
			},
		},
		Actions: []AlertAction{
			{
				ActionTypeID: ActionTypeWebhook,
				ActionParams: actionParams,
			},
		},
	}

	return c.CreateAlertConfiguration(ctx, config)
}

// CreateTemperatureAlert создаёт алерт для температуры (выше или ниже порога)
func (c *Client) CreateTemperatureAlert(ctx context.Context, name string, sensorID int64, webhookID string, thresholdCelsius float64, isAbove bool, durationMs int64, applyToAll bool) (*AlertConfiguration, error) {
	// Конвертируем Цельсии в милли-Цельсии
	thresholdMilliC := int(thresholdCelsius * 1000)

	triggerTypeID := TriggerTypeTemperatureAbove
	if !isAbove {
		triggerTypeID = TriggerTypeTemperatureBelow
	}

	triggerParams := map[string]interface{}{
		"temperature": map[string]interface{}{
			"sensorIds":               []int64{sensorID},
			"thresholdMilliC":         thresholdMilliC,
			"minDurationMilliseconds": durationMs,
		},
	}

	actionParams := map[string]interface{}{
		"webhooks": map[string]interface{}{
			"webhookIds":  []string{webhookID},
			"payloadType": "enriched",
		},
	}

	config := AlertConfiguration{
		Name:      name,
		IsEnabled: true,
		Scope: AlertScope{
			All: applyToAll,
		},
		Triggers: []AlertTrigger{
			{
				TriggerTypeID: triggerTypeID,
				TriggerParams: triggerParams,
			},
		},
		Actions: []AlertAction{
			{
				ActionTypeID: ActionTypeWebhook,
				ActionParams: actionParams,
			},
		},
	}

	return c.CreateAlertConfiguration(ctx, config)
}

// CreateHumidityAlert создаёт алерт для влажности (выше или ниже порога)
func (c *Client) CreateHumidityAlert(ctx context.Context, name string, sensorID int64, webhookID string, thresholdPercent int, isAbove bool, durationMs int64, applyToAll bool) (*AlertConfiguration, error) {
	triggerTypeID := TriggerTypeHumidityAbove
	if !isAbove {
		triggerTypeID = TriggerTypeHumidityBelow
	}

	triggerParams := map[string]interface{}{
		"humidity": map[string]interface{}{
			"sensorIds":               []int64{sensorID},
			"thresholdPercent":        thresholdPercent,
			"minDurationMilliseconds": durationMs,
		},
	}

	actionParams := map[string]interface{}{
		"webhooks": map[string]interface{}{
			"webhookIds":  []string{webhookID},
			"payloadType": "enriched",
		},
	}

	config := AlertConfiguration{
		Name:      name,
		IsEnabled: true,
		Scope: AlertScope{
			All: applyToAll,
		},
		Triggers: []AlertTrigger{
			{
				TriggerTypeID: triggerTypeID,
				TriggerParams: triggerParams,
			},
		},
		Actions: []AlertAction{
			{
				ActionTypeID: ActionTypeWebhook,
				ActionParams: actionParams,
			},
		},
	}

	return c.CreateAlertConfiguration(ctx, config)
}

// CreateDoorOpenAlert создаёт алерт для открытия двери
func (c *Client) CreateDoorOpenAlert(ctx context.Context, name string, sensorID int64, webhookID string, durationMs int64, applyToAll bool) (*AlertConfiguration, error) {
	triggerParams := map[string]interface{}{
		"door": map[string]interface{}{
			"sensorIds":               []int64{sensorID},
			"minDurationMilliseconds": durationMs,
		},
	}

	actionParams := map[string]interface{}{
		"webhooks": map[string]interface{}{
			"webhookIds":  []string{webhookID},
			"payloadType": "enriched",
		},
	}

	config := AlertConfiguration{
		Name:      name,
		IsEnabled: true,
		Scope: AlertScope{
			All: applyToAll,
		},
		Triggers: []AlertTrigger{
			{
				TriggerTypeID: TriggerTypeDoorOpen,
				TriggerParams: triggerParams,
			},
		},
		Actions: []AlertAction{
			{
				ActionTypeID: ActionTypeWebhook,
				ActionParams: actionParams,
			},
		},
	}

	return c.CreateAlertConfiguration(ctx, config)
}

// ============================================================================
// WEBHOOK HANDLER ДЛЯ ОБРАБОТКИ ВХОДЯЩИХ СОБЫТИЙ
// ============================================================================

// WebhookHandler обрабатывает входящие webhook события от Samsara
type WebhookHandler struct {
	// Callbacks для транспортных событий
	OnGeofenceEntry func(event *AlertEvent) error
	OnGeofenceExit  func(event *AlertEvent) error
	OnMovement      func(event *AlertEvent) error
	OnSpeeding      func(event *AlertEvent) error
	OnEngineIdle    func(event *AlertEvent) error
	OnVehicleFault  func(event *AlertEvent) error
	OnHarshEvent    func(event *AlertEvent) error
	OnEngineOn      func(event *AlertEvent) error
	OnEngineOff     func(event *AlertEvent) error

	// Native event-type callbacks (raw JSON payload, since each has its own schema)
	OnEngineFaultOn         func(eventID string, eventMs int64, payload json.RawMessage) error
	OnEngineFaultOff        func(eventID string, eventMs int64, payload json.RawMessage) error
	OnIssueCreated          func(eventID string, eventMs int64, payload json.RawMessage) error
	OnPredictiveMaintenance func(eventID string, eventMs int64, payload json.RawMessage) error
	OnGatewayUnplugged      func(eventID string, eventMs int64, payload json.RawMessage) error
	OnDvirSubmitted         func(eventID string, eventMs int64, payload json.RawMessage) error

	// Callbacks для температурных/сенсорных событий
	OnTemperatureAbove func(event *AlertEvent) error
	OnTemperatureBelow func(event *AlertEvent) error
	OnHumidityAbove    func(event *AlertEvent) error
	OnHumidityBelow    func(event *AlertEvent) error
	OnDoorOpen         func(event *AlertEvent) error
	OnDoorClosed       func(event *AlertEvent) error
	OnReeferTempAbove  func(event *AlertEvent) error
	OnReeferTempBelow  func(event *AlertEvent) error

	// Callbacks для адресных событий
	OnAddressCreated func(address *Address) error
	OnAddressUpdated func(address *Address) error
	OnAddressDeleted func(addressID string) error
}

// NewWebhookHandler создаёт новый обработчик webhook
func NewWebhookHandler() *WebhookHandler {
	return &WebhookHandler{}
}

// ParseWebhookRequest парсит входящий webhook запрос
func (h *WebhookHandler) ParseWebhookRequest(body []byte) (*WebhookEvent, error) {
	var event WebhookEvent
	if err := json.Unmarshal(body, &event); err != nil {
		return nil, fmt.Errorf("failed to parse webhook event: %w", err)
	}
	if len(event.Event) == 0 {
		event.Event = event.Data
	}
	if event.EventMs == 0 {
		event.EventMs = rfc3339Ms(event.EventTime)
	}
	return &event, nil
}

// rfc3339Ms returns 0, "time unknown", for a missing or unreadable time.
func rfc3339Ms(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// HandleWebhook обрабатывает входящее webhook событие
func (h *WebhookHandler) HandleWebhook(event *WebhookEvent) error {
	switch event.EventType {
	case EventTypeAlert:
		return h.handleAlert(event)
	case EventTypeAddressCreated:
		if h.OnAddressCreated != nil {
			var data struct {
				Address Address `json:"address"`
			}
			if err := json.Unmarshal(event.Event, &data); err != nil {
				return fmt.Errorf("failed to parse address event: %w", err)
			}
			return h.OnAddressCreated(&data.Address)
		}
	case EventTypeAddressUpdated:
		if h.OnAddressUpdated != nil {
			var data struct {
				Address Address `json:"address"`
			}
			if err := json.Unmarshal(event.Event, &data); err != nil {
				return fmt.Errorf("failed to parse address event: %w", err)
			}
			return h.OnAddressUpdated(&data.Address)
		}
	case EventTypeAddressDeleted:
		if h.OnAddressDeleted != nil {
			var data struct {
				AddressID string `json:"addressId"`
			}
			if err := json.Unmarshal(event.Event, &data); err != nil {
				return fmt.Errorf("failed to parse address deletion: %w", err)
			}
			return h.OnAddressDeleted(data.AddressID)
		}
	case EventTypeGeofenceEntry:
		alertEvent := &AlertEvent{
			StartMs: event.EventMs,
			Details: "Vehicle entered geofence",
		}
		json.Unmarshal(event.Event, alertEvent)

		if h.OnGeofenceEntry != nil {
			return h.OnGeofenceEntry(alertEvent)
		}

	case EventTypeGeofenceExit:
		alertEvent := &AlertEvent{
			StartMs: event.EventMs,
			Details: "Vehicle exited geofence",
		}
		json.Unmarshal(event.Event, alertEvent)

		if h.OnGeofenceExit != nil {
			return h.OnGeofenceExit(alertEvent)
		}
	case EventTypeEngineFaultOn:
		if h.OnEngineFaultOn != nil {
			return h.OnEngineFaultOn(event.EventID, event.EventMs, event.Event)
		}
	case EventTypeEngineFaultOff:
		if h.OnEngineFaultOff != nil {
			return h.OnEngineFaultOff(event.EventID, event.EventMs, event.Event)
		}
	case EventTypeIssueCreated:
		if h.OnIssueCreated != nil {
			return h.OnIssueCreated(event.EventID, event.EventMs, event.Event)
		}
	case EventTypePredictiveMaintenance:
		if h.OnPredictiveMaintenance != nil {
			return h.OnPredictiveMaintenance(event.EventID, event.EventMs, event.Event)
		}
	case EventTypeGatewayUnplugged:
		if h.OnGatewayUnplugged != nil {
			return h.OnGatewayUnplugged(event.EventID, event.EventMs, event.Event)
		}
	case EventTypeDvirSubmitted:
		if h.OnDvirSubmitted != nil {
			return h.OnDvirSubmitted(event.EventID, event.EventMs, event.Event)
		}
	}
	return nil
}

// handleAlert reads both formats of an AlertIncident.
func (h *WebhookHandler) handleAlert(event *WebhookEvent) error {
	var incident alertIncident
	if err := json.Unmarshal(event.Event, &incident); err != nil {
		return fmt.Errorf("failed to parse alert event: %w", err)
	}
	if len(incident.Conditions) > 0 {
		return h.handleAlertIncident(event, &incident)
	}
	return h.handleAlertEvent(event)
}

// alertIncident is the Webhooks 2.0 content of an AlertIncident:
// https://developers.samsara.com/docs/alertincident
// Of the condition details only harshEvent is read, the one alert we order.
type alertIncident struct {
	HappenedAtTime string `json:"happenedAtTime"`
	IncidentURL    string `json:"incidentUrl"`
	IsResolved     bool   `json:"isResolved"`
	Conditions     []struct {
		Description string `json:"description"`
		Details     struct {
			HarshEvent *struct {
				Vehicle *struct {
					ID     string `json:"id"`
					Name   string `json:"name"`
					Serial string `json:"serial"`
				} `json:"vehicle"`
			} `json:"harshEvent"`
		} `json:"details"`
	} `json:"conditions"`
}

// handleAlertIncident passes each harsh event on in the shape of the older format.
func (h *WebhookHandler) handleAlertIncident(event *WebhookEvent, incident *alertIncident) error {
	if h.OnHarshEvent == nil {
		return nil
	}
	startMs := rfc3339Ms(incident.HappenedAtTime)
	if startMs == 0 {
		startMs = event.EventMs
	}
	for _, cond := range incident.Conditions {
		harsh := cond.Details.HarshEvent
		if harsh == nil {
			continue
		}
		alert := &AlertEvent{
			AlertEventURL:             incident.IncidentURL,
			AlertConditionDescription: cond.Description,
			AlertConditionID:          AlertConditionHarshEvent,
			OrgID:                     event.OrgID,
			Resolved:                  incident.IsResolved,
			StartMs:                   startMs,
		}
		if v := harsh.Vehicle; v != nil {
			id, err := strconv.ParseInt(v.ID, 10, 64)
			if err != nil {
				return fmt.Errorf("failed to parse alert vehicle id: %w", err)
			}
			alert.Device = &AlertDevice{ID: id, Name: v.Name, Serial: v.Serial}
		}
		if err := h.OnHarshEvent(alert); err != nil {
			return err
		}
	}
	return nil
}

// handleAlertEvent обрабатывает Alert события
func (h *WebhookHandler) handleAlertEvent(event *WebhookEvent) error {
	var alertEvent AlertEvent
	if err := json.Unmarshal(event.Event, &alertEvent); err != nil {
		return fmt.Errorf("failed to parse alert event: %w", err)
	}

	switch alertEvent.AlertConditionID {
	case AlertConditionDeviceLocationInsideGeofence:
		if h.OnGeofenceEntry != nil {
			return h.OnGeofenceEntry(&alertEvent)
		}
	case AlertConditionDeviceLocationOutsideGeofence:
		if h.OnGeofenceExit != nil {
			return h.OnGeofenceExit(&alertEvent)
		}
	case AlertConditionDeviceMovement:
		if h.OnMovement != nil {
			return h.OnMovement(&alertEvent)
		}
	case AlertConditionDeviceSpeedAbove, AlertConditionDeviceSpeedAboveSpeedLimit:
		if h.OnSpeeding != nil {
			return h.OnSpeeding(&alertEvent)
		}
	case AlertConditionEngineIdle:
		if h.OnEngineIdle != nil {
			return h.OnEngineIdle(&alertEvent)
		}
	case AlertConditionDeviceHasVehicleFault:
		if h.OnVehicleFault != nil {
			return h.OnVehicleFault(&alertEvent)
		}
	case AlertConditionHarshEvent:
		if h.OnHarshEvent != nil {
			return h.OnHarshEvent(&alertEvent)
		}
	// Temperature-related alerts
	case AlertConditionTemperatureAbove:
		if h.OnTemperatureAbove != nil {
			return h.OnTemperatureAbove(&alertEvent)
		}
	case AlertConditionTemperatureBelow:
		if h.OnTemperatureBelow != nil {
			return h.OnTemperatureBelow(&alertEvent)
		}
	case AlertConditionHumidityAbove:
		if h.OnHumidityAbove != nil {
			return h.OnHumidityAbove(&alertEvent)
		}
	case AlertConditionHumidityBelow:
		if h.OnHumidityBelow != nil {
			return h.OnHumidityBelow(&alertEvent)
		}
	case AlertConditionReeferTemperatureAbove:
		if h.OnReeferTempAbove != nil {
			return h.OnReeferTempAbove(&alertEvent)
		}
	case AlertConditionReeferTemperatureBelow:
		if h.OnReeferTempBelow != nil {
			return h.OnReeferTempBelow(&alertEvent)
		}
	case AlertConditionDoorOpen:
		if h.OnDoorOpen != nil {
			return h.OnDoorOpen(&alertEvent)
		}
	case AlertConditionDoorClosed:
		if h.OnDoorClosed != nil {
			return h.OnDoorClosed(&alertEvent)
		}
	}

	return nil
}

// HTTPHandler создаёт HTTP handler для webhook endpoint
func (h *WebhookHandler) HTTPHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "Failed to read request body", http.StatusBadRequest)
			return
		}
		defer r.Body.Close()

		event, err := h.ParseWebhookRequest(body)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to parse webhook: %v", err), http.StatusBadRequest)
			return
		}

		if err := h.HandleWebhook(event); err != nil {
			http.Error(w, fmt.Sprintf("Failed to handle webhook: %v", err), http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	}
}

// GeofenceMonitor предоставляет удобные функции для мониторинга геозон
type GeofenceMonitor struct {
	client  *Client
	handler *WebhookHandler
}

// NewGeofenceMonitor создаёт новый монитор геозон
func NewGeofenceMonitor(client *Client) *GeofenceMonitor {
	return &GeofenceMonitor{
		client:  client,
		handler: NewWebhookHandler(),
	}
}

// OnVehicleEntersGeofence устанавливает callback для входа в геозону
func (m *GeofenceMonitor) OnVehicleEntersGeofence(callback func(deviceID int64, deviceName, vin string, details string, timestamp time.Time) error) {
	m.handler.OnGeofenceEntry = func(event *AlertEvent) error {
		timestamp := time.Unix(event.StartMs/1000, (event.StartMs%1000)*1000000)
		if event.Device != nil {
			return callback(event.Device.ID, event.Device.Name, event.Device.VIN, event.Details, timestamp)
		}
		return fmt.Errorf("no device information in geofence entry event")
	}
}

// OnVehicleExitsGeofence устанавливает callback для выхода из геозоны
func (m *GeofenceMonitor) OnVehicleExitsGeofence(callback func(deviceID int64, deviceName, vin string, details string, timestamp time.Time) error) {
	m.handler.OnGeofenceExit = func(event *AlertEvent) error {
		timestamp := time.Unix(event.StartMs/1000, (event.StartMs%1000)*1000000)
		if event.Device != nil {
			return callback(event.Device.ID, event.Device.Name, event.Device.VIN, event.Details, timestamp)
		}
		return fmt.Errorf("no device information in geofence exit event")
	}
}

// GetWebhookHandler возвращает webhook handler
func (m *GeofenceMonitor) GetWebhookHandler() *WebhookHandler {
	return m.handler
}

// CreateFullGeofenceSetup создаёт полную настройку геозоны за один вызов
func CreateFullGeofenceSetup(client *Client, ctx context.Context, name, address string, radius int, webhookURL string) error {
	// 1. Создаём геозону
	geofence, err := client.CreateCircularGeofence(ctx, name, address, radius, 0, 0)
	if err != nil {
		return fmt.Errorf("failed to create geofence: %w", err)
	}

	// 2. Создаём webhook
	webhook, err := client.CreateGeofenceWebhook(ctx, name+" Webhook", webhookURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create webhook: %w", err)
	}

	// 3. Создаём алерт для входа
	_, err = client.CreateGeofenceAlert(ctx, name+" Entry", geofence.ID, webhook.ID, true, true)
	if err != nil {
		return fmt.Errorf("failed to create entry alert: %w", err)
	}

	// 4. Создаём алерт для выхода
	_, err = client.CreateGeofenceAlert(ctx, name+" Exit", geofence.ID, webhook.ID, false, true)
	if err != nil {
		return fmt.Errorf("failed to create exit alert: %w", err)
	}

	return nil
}

// TemperatureMonitor предоставляет удобные функции для мониторинга температуры
type TemperatureMonitor struct {
	client  *Client
	handler *WebhookHandler
}

// NewTemperatureMonitor создаёт новый монитор температуры
func NewTemperatureMonitor(client *Client) *TemperatureMonitor {
	return &TemperatureMonitor{
		client:  client,
		handler: NewWebhookHandler(),
	}
}

// OnTemperatureExceedsThreshold устанавливает callback для превышения температуры
func (m *TemperatureMonitor) OnTemperatureExceedsThreshold(callback func(sensorID int64, sensorName string, tempCelsius float64, details string, timestamp time.Time) error) {
	m.handler.OnTemperatureAbove = func(event *AlertEvent) error {
		timestamp := time.Unix(event.StartMs/1000, (event.StartMs%1000)*1000000)
		// Парсим температуру из details или других полей
		// В реальном случае Samsara может передавать дополнительные данные в event
		if event.Device != nil {
			// Преобразуем milliC в Celsius для удобства
			tempCelsius := 0.0 // В реальности нужно извлечь из event
			return callback(event.Device.ID, event.Device.Name, tempCelsius, event.Details, timestamp)
		}
		return fmt.Errorf("no sensor information in temperature event")
	}
}

// OnTemperatureBelowThreshold устанавливает callback для падения температуры ниже порога
func (m *TemperatureMonitor) OnTemperatureBelowThreshold(callback func(sensorID int64, sensorName string, tempCelsius float64, details string, timestamp time.Time) error) {
	m.handler.OnTemperatureBelow = func(event *AlertEvent) error {
		timestamp := time.Unix(event.StartMs/1000, (event.StartMs%1000)*1000000)
		if event.Device != nil {
			tempCelsius := 0.0 // В реальности нужно извлечь из event
			return callback(event.Device.ID, event.Device.Name, tempCelsius, event.Details, timestamp)
		}
		return fmt.Errorf("no sensor information in temperature event")
	}
}

// OnHumidityExceedsThreshold устанавливает callback для превышения влажности
func (m *TemperatureMonitor) OnHumidityExceedsThreshold(callback func(sensorID int64, sensorName string, humidityPercent float64, details string, timestamp time.Time) error) {
	m.handler.OnHumidityAbove = func(event *AlertEvent) error {
		timestamp := time.Unix(event.StartMs/1000, (event.StartMs%1000)*1000000)
		if event.Device != nil {
			humidityPercent := 0.0 // В реальности нужно извлечь из event
			return callback(event.Device.ID, event.Device.Name, humidityPercent, event.Details, timestamp)
		}
		return fmt.Errorf("no sensor information in humidity event")
	}
}

// OnDoorOpen устанавливает callback для открытия двери
func (m *TemperatureMonitor) OnDoorOpen(callback func(sensorID int64, sensorName string, details string, timestamp time.Time) error) {
	m.handler.OnDoorOpen = func(event *AlertEvent) error {
		timestamp := time.Unix(event.StartMs/1000, (event.StartMs%1000)*1000000)
		if event.Device != nil {
			return callback(event.Device.ID, event.Device.Name, event.Details, timestamp)
		}
		return fmt.Errorf("no sensor information in door event")
	}
}

// OnDoorClosed устанавливает callback для закрытия двери
func (m *TemperatureMonitor) OnDoorClosed(callback func(sensorID int64, sensorName string, details string, timestamp time.Time) error) {
	m.handler.OnDoorClosed = func(event *AlertEvent) error {
		timestamp := time.Unix(event.StartMs/1000, (event.StartMs%1000)*1000000)
		if event.Device != nil {
			return callback(event.Device.ID, event.Device.Name, event.Details, timestamp)
		}
		return fmt.Errorf("no sensor information in door event")
	}
}

// GetWebhookHandler возвращает webhook handler
func (m *TemperatureMonitor) GetWebhookHandler() *WebhookHandler {
	return m.handler
}

// CreateFullTemperatureMonitoringSetup создаёт полную настройку мониторинга температуры
func CreateFullTemperatureMonitoringSetup(client *Client, ctx context.Context, name string, sensorID int64, webhookURL string, tempThresholdCelsius float64) error {
	// 1. Создаём webhook для температурных событий
	webhook, err := client.CreateWebhook(ctx, WebhookDefinition{
		Name:       name + " Temperature Webhook",
		URL:        webhookURL,
		EventTypes: []string{string(EventTypeAlert)},
	})
	if err != nil {
		return fmt.Errorf("failed to create webhook: %w", err)
	}

	// 2. Создаём алерт для превышения температуры
	_, err = client.CreateTemperatureAlert(ctx, name+" High Temp", sensorID, webhook.ID, tempThresholdCelsius, true, 0, false)
	if err != nil {
		return fmt.Errorf("failed to create high temperature alert: %w", err)
	}

	// 3. Создаём алерт для падения температуры
	_, err = client.CreateTemperatureAlert(ctx, name+" Low Temp", sensorID, webhook.ID, tempThresholdCelsius-10, false, 0, false)
	if err != nil {
		return fmt.Errorf("failed to create low temperature alert: %w", err)
	}

	return nil
}

// ============================================================================
// МЕТОДЫ ДЛЯ РАБОТЫ С ВОДИТЕЛЯМИ И SAFETY SCORE
// ============================================================================

// ListDrivers получает список всех водителей
func (c *Client) ListDrivers(ctx context.Context) (drivers []SamsaraDriver, err error) {
	var allDrivers []SamsaraDriver
	cursor := ""

	for {
		path := "/fleet/drivers"
		if cursor != "" {
			path += "?after=" + cursor
		}

		resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}

		var listResponse DriverListResponse
		if decodeErr := json.NewDecoder(resp.Body).Decode(&listResponse); decodeErr != nil {
			resp.Body.Close()
			return nil, fmt.Errorf("failed to decode drivers response: %w", decodeErr)
		}
		resp.Body.Close()

		allDrivers = append(allDrivers, listResponse.Data...)

		if !listResponse.Pagination.HasNextPage || listResponse.Pagination.EndCursor == "" {
			break
		}
		cursor = listResponse.Pagination.EndCursor
	}

	return allDrivers, nil
}

// GetDriver получает информацию о конкретном водителе по Samsara ID
func (c *Client) GetDriver(ctx context.Context, driverID string) (driver *SamsaraDriver, err error) {
	path := fmt.Sprintf("/fleet/drivers/%s", driverID)
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var driverResponse DriverResponse
	if err := json.NewDecoder(resp.Body).Decode(&driverResponse); err != nil {
		return nil, fmt.Errorf("failed to decode driver response: %w", err)
	}

	return &driverResponse.Data, nil
}

// GetDriverSafetyScore получает Safety Score водителя за указанный период
// Legacy API: GET /v1/fleet/drivers/{driverId}/safety/score?startMs=&endMs=
// Duration (endMs - startMs) must be >= 1 hour.
func (c *Client) GetDriverSafetyScore(ctx context.Context, driverID string, startTime, endTime time.Time) (score *DriverSafetyScore, err error) {
	path := fmt.Sprintf("/v1/fleet/drivers/%s/safety/score?startMs=%d&endMs=%d",
		driverID, startTime.UnixMilli(), endTime.UnixMilli())

	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	var result DriverSafetyScore
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode safety score response: %w", err)
	}

	return &result, nil
}

// TestConnection validates the API key by making a lightweight authenticated
// request (GET /fleet/vehicles?limit=1). Returns nil on success,
// ErrInvalidCredentials on 401/403, or a wrapped error otherwise.
func (c *Client) TestConnection(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.host+"/fleet/vehicles?limit=1", nil)
	if err != nil {
		return fmt.Errorf("samsara: failed to create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("samsara: network error: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrInvalidCredentials
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("samsara: status %d: %s", resp.StatusCode, string(body))
	}
	return nil
}
