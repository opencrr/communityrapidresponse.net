/**
 * Build a verification request from form data.
 * @param {Object} formData - Form data with street_address, unit, city, state, zip_code
 * @returns {Object} Request body ready to send to the server
 */
export function buildVerificationRequest(formData) {
    const address = {
        line1: (formData.street_address || '').trim(),
        city: (formData.city || '').trim(),
        state: formData.state,
        postal_code: (formData.zip_code || '').trim(),
    };

    const unit = (formData.unit || '').trim();
    if (unit) {
        address.line2 = unit;
    }

    return {
        address,
    };
}
