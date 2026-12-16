package apisidecar

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/api/httputils"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"gorm.io/gorm"
)

// maxAttributeNameLength is the width of private.attributes.name.
const maxAttributeNameLength = 255

// PutAttributes Sidecar
//
//	@Summary		Replace Sidecar Attributes
//	@Description	Replace the attributes on every listener of a sidecar. A rule tagged with one of them runs on the sidecar where the sidecar can run it; the answer says where each rule runs and why it does not run elsewhere. Removing the Compliance Pack attribute opts this sidecar out of the pack. A name that does not exist is created.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			nameOrID	path		string								true	"Name or UUID of the sidecar"
//	@Param			request		body		openapi.SidecarAttributesRequest	true	"The attribute names"
//	@Success		200			{object}	openapi.SidecarResponse
//	@Failure		400,404,422,500	{object}	openapi.HTTPError
//	@Router			/sidecars/{nameOrID}/attributes [put]
func PutAttributes(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	sidecar := sidecarOfPath(c)
	if sidecar == nil {
		return
	}
	var req openapi.SidecarAttributesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	names := []string{}
	for _, n := range req.Attributes {
		n = strings.TrimSpace(n)
		if n == "" {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"message": "an attribute name cannot be empty"})
			return
		}
		// The column is VARCHAR(255), which counts characters, not bytes.
		if utf8.RuneCountInString(n) > maxAttributeNameLength {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"message": fmt.Sprintf("an attribute name has at most %d characters", maxAttributeNameLength)})
			return
		}
		if !containsString(names, n) {
			names = append(names, n)
		}
	}
	orgID, err := uuid.Parse(ctx.OrgID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "invalid organization id")
		return
	}

	// The row lock orders this write with the configuration writes, which
	// create and remove the listener mirrors that carry the attributes.
	err = models.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := models.GetSidecarByNameOrIDForUpdate(tx, sidecar.OrgID, sidecar.ID); err != nil {
			return err
		}
		return models.SetSidecarAttributesTx(tx, orgID, sidecar.ID, names)
	})
	switch {
	case errors.Is(err, models.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"message": "sidecar not found"})
		return
	case errors.Is(err, models.ErrSidecarHasNoListener):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return
	case err != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed storing the sidecar attributes")
		return
	}
	saved, err := models.GetSidecarByNameOrID(models.DB, ctx.OrgID, sidecar.ID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed fetching sidecar")
		return
	}
	c.JSON(http.StatusOK, Response(ctx.OrgID, *saved))
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
