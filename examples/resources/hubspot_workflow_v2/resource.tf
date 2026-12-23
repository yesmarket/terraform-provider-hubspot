# A ticket workflow in HubSpot's new builder, run on demand from a record.
resource "hubspot_workflow_v2" "tag_request" {
  name    = "Tag request on demand"
  enabled = true # published

  definition_json = jsonencode({
    triggerCriteria = {
      objectTypeId = "0-5"
      runSettings  = { runBehavior = "EVERY_TIME" }
      triggers     = [{ triggerTypeIdentifier = "e_manual_trigger", objectTypeId = "0-5" }]
    }
    startActionId = "1"
    actions = [{
      id           = "1"
      type         = "SINGLE_CONNECTION"
      actionTypeId = "0-5"
      fields = {
        propertyName            = { value = { type = "STATIC_VALUE", value = "hs_ticket_priority" } }
        value                   = { value = { type = "STATIC_VALUE", value = "HIGH" } }
        targetObjectsInputField = { value = { type = "SINGLE_OBJECT_COORDINATES", coordinatesToken = "enrolled_object" } }
      }
    }]
  })
}
